package validate

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// QualityFlag represents a data quality issue recorded in data_quality_flags.
type QualityFlag struct {
	FactoryID int
	MachineID *int
	TS        *time.Time
	Kind      string
	Detail    string
}

// RawReading is a parsed row from readings.csv before/during validation.
type RawReading struct {
	TS           time.Time
	MachineCode  string // empty = factory-level meter
	Resource     string // electricity, water, gas
	Value        float64
	Unit         string
	IsCumulative bool
}

// CleanReading is a validated, unit-normalized reading ready for DB upsert.
type CleanReading struct {
	FactoryID int
	MachineID *int
	Resource  string
	TS        time.Time
	Value     float64
	Unit      string
	Quality   string // measured | estimated
}

// MachineInfo holds machine metadata needed for validation.
type MachineInfo struct {
	ID      int
	Code    string
	RatedKW float64
}

// RawBatchUsage is a parsed row from batches.csv.
type RawBatchUsage struct {
	BatchCode   string
	ProductCode string
	MachineCode string
	Start       time.Time
	End         time.Time
	Quantity    float64
	Flexible    bool
	WindowStart *time.Time
	WindowEnd   *time.Time
	Weight      float64
}

// CleanBatchUsage is a validated batch usage row.
type CleanBatchUsage struct {
	BatchCode   string
	ProductID   int
	ProductCode string
	MachineID   int
	MachineCode string
	Start       time.Time
	End         time.Time
	Quantity    float64
	Flexible    bool
	WindowStart *time.Time
	WindowEnd   *time.Time
	Weight      float64
}

// CanonicalUnit returns the canonical unit and conversion factor for a resource/unit pair.
func CanonicalUnit(resource, unit string) (canonical string, factor float64, converted bool, ok bool) {
	u := strings.TrimSpace(strings.ToLower(unit))
	switch resource {
	case "electricity":
		switch u {
		case "kwh":
			return "kWh", 1.0, false, true
		case "wh":
			return "kWh", 0.001, true, true
		case "mwh":
			return "kWh", 1000.0, true, true
		}
	case "water":
		switch u {
		case "l", "liter", "liters", "litre", "litres":
			return "L", 1.0, false, true
		case "m3":
			return "L", 1000.0, true, true
		case "ml":
			return "L", 0.001, true, true
		}
	case "gas":
		switch u {
		case "m3":
			return "m3", 1.0, false, true
		case "l":
			return "m3", 0.001, true, true
		}
	}
	return "", 0, false, false
}

// ValidateReadings applies all Section 7 rules to raw readings:
// - Unknown machine code -> reject, flag
// - Negative value -> reject, flag
// - Unit mismatch -> convert to canonical unit, flag
// - Cumulative counter reset -> treat delta as missing, flag
// - Duplicate reading (same meter + ts) -> keep latest, flag
// - Machine reading far above rated power (> 1.5 * rated_kw * 0.25) -> flag suspicious
// - Missing 15-minute intervals -> linear interpolation (quality=estimated), flag
func ValidateReadings(
	factoryID int,
	rows []RawReading,
	machines map[string]MachineInfo,
) (clean []CleanReading, flags []QualityFlag, rejected int) {
	type seriesKey struct {
		machineCode string
		resource    string
	}
	grouped := map[seriesKey][]RawReading{}

	for _, r := range rows {
		res := strings.TrimSpace(strings.ToLower(r.Resource))
		if res != "electricity" && res != "water" && res != "gas" {
			rejected++
			ts := r.TS
			flags = append(flags, QualityFlag{
				FactoryID: factoryID,
				TS:        &ts,
				Kind:      "unknown_resource",
				Detail:    fmt.Sprintf("Rejected row with unknown resource %q", r.Resource),
			})
			continue
		}

		var machID *int
		var mInfo MachineInfo
		if r.MachineCode != "" {
			info, exists := machines[r.MachineCode]
			if !exists {
				rejected++
				ts := r.TS
				flags = append(flags, QualityFlag{
					FactoryID: factoryID,
					TS:        &ts,
					Kind:      "unknown_machine",
					Detail:    fmt.Sprintf("Rejected reading for unknown machine code %q", r.MachineCode),
				})
				continue
			}
			mInfo = info
			idCopy := info.ID
			machID = &idCopy
		}

		if r.Value < 0 {
			rejected++
			ts := r.TS
			flags = append(flags, QualityFlag{
				FactoryID: factoryID,
				MachineID: machID,
				TS:        &ts,
				Kind:      "negative_value",
				Detail:    fmt.Sprintf("Rejected negative %s reading (%.4f %s) on %s", res, r.Value, r.Unit, meterLabel(r.MachineCode)),
			})
			continue
		}

		canon, factor, converted, ok := CanonicalUnit(res, r.Unit)
		if !ok {
			rejected++
			ts := r.TS
			flags = append(flags, QualityFlag{
				FactoryID: factoryID,
				MachineID: machID,
				TS:        &ts,
				Kind:      "unknown_unit",
				Detail:    fmt.Sprintf("Rejected reading with unsupported unit %q for %s", r.Unit, res),
			})
			continue
		}

		val := r.Value * factor
		if converted {
			ts := r.TS
			flags = append(flags, QualityFlag{
				FactoryID: factoryID,
				MachineID: machID,
				TS:        &ts,
				Kind:      "unit_mismatch",
				Detail:    fmt.Sprintf("Converted %.4f %s to %.4f %s on %s", r.Value, r.Unit, val, canon, meterLabel(r.MachineCode)),
			})
		}

		if machID != nil && res == "electricity" && !r.IsCumulative {
			limit := 1.5 * mInfo.RatedKW * 0.25
			if val > limit {
				ts := r.TS
				flags = append(flags, QualityFlag{
					FactoryID: factoryID,
					MachineID: machID,
					TS:        &ts,
					Kind:      "above_rated_power",
					Detail:    fmt.Sprintf("Suspicious reading %.4f kWh exceeds 1.5x rated (%.4f kWh) on %s", val, limit, r.MachineCode),
				})
			}
		}

		r.Resource = res
		r.Value = val
		r.Unit = canon
		key := seriesKey{machineCode: r.MachineCode, resource: res}
		grouped[key] = append(grouped[key], r)
	}

	// Process each meter+resource series: cumulative conversion, deduplication, and 15-min gap interpolation
	for key, series := range grouped {
		sort.SliceStable(series, func(i, j int) bool {
			return series[i].TS.Before(series[j].TS)
		})

		var machID *int
		if key.machineCode != "" {
			idCopy := machines[key.machineCode].ID
			machID = &idCopy
		}

		// Handle cumulative counters if flagged
		if len(series) > 0 && series[0].IsCumulative {
			var deltas []RawReading
			for i := 1; i < len(series); i++ {
				if series[i].TS.Equal(series[i-1].TS) {
					continue
				}
				diff := series[i].Value - series[i-1].Value
				if diff < 0 {
					ts := series[i].TS
					flags = append(flags, QualityFlag{
						FactoryID: factoryID,
						MachineID: machID,
						TS:        &ts,
						Kind:      "counter_reset",
						Detail:    fmt.Sprintf("Cumulative counter reset on %s %s (%.4f -> %.4f); treated delta as missing", meterLabel(key.machineCode), key.resource, series[i-1].Value, series[i].Value),
					})
					continue // leave as missing for interpolation
				}
				r := series[i]
				r.Value = diff
				deltas = append(deltas, r)
			}
			series = deltas
		}

		// Deduplicate (keep latest)
		byTS := map[int64]RawReading{}
		var orderedTS []int64
		for _, r := range series {
			sec := r.TS.Unix()
			if _, exists := byTS[sec]; exists {
				ts := r.TS
				flags = append(flags, QualityFlag{
					FactoryID: factoryID,
					MachineID: machID,
					TS:        &ts,
					Kind:      "duplicate_reading",
					Detail:    fmt.Sprintf("Duplicate %s reading on %s at %s; kept latest (%.4f %s)", key.resource, meterLabel(key.machineCode), r.TS.Format(time.RFC3339), r.Value, r.Unit),
				})
			} else {
				orderedTS = append(orderedTS, sec)
			}
			byTS[sec] = r
		}
		sort.Slice(orderedTS, func(i, j int) bool { return orderedTS[i] < orderedTS[j] })

		if len(orderedTS) == 0 {
			continue
		}

		// Emit measured points and linearly interpolate missing 15-min intervals
		for i, sec := range orderedTS {
			curr := byTS[sec]
			clean = append(clean, CleanReading{
				FactoryID: factoryID,
				MachineID: machID,
				Resource:  curr.Resource,
				TS:        curr.TS.UTC(),
				Value:     round4(curr.Value),
				Unit:      curr.Unit,
				Quality:   "measured",
			})

			if i+1 < len(orderedTS) {
				nextSec := orderedTS[i+1]
				gap := nextSec - sec
				const stepSec int64 = 15 * 60
				if gap > stepSec && gap <= 24*3600 {
					steps := int(gap / stepSec)
					next := byTS[nextSec]
					for s := 1; s < steps; s++ {
						frac := float64(s) / float64(steps)
						interpVal := curr.Value + frac*(next.Value-curr.Value)
						interpTS := time.Unix(sec+int64(s)*stepSec, 0).UTC()
						flags = append(flags, QualityFlag{
							FactoryID: factoryID,
							MachineID: machID,
							TS:        &interpTS,
							Kind:      "missing_interval",
							Detail:    fmt.Sprintf("Missing 15-min %s interval on %s at %s; linearly interpolated %.4f %s", key.resource, meterLabel(key.machineCode), interpTS.Format(time.RFC3339), interpVal, curr.Unit),
						})
						clean = append(clean, CleanReading{
							FactoryID: factoryID,
							MachineID: machID,
							Resource:  curr.Resource,
							TS:        interpTS,
							Value:     round4(interpVal),
							Unit:      curr.Unit,
							Quality:   "estimated",
						})
					}
				}
			}
		}
	}

	return clean, flags, rejected
}

// ValidateBatches applies Section 7 batch rules:
// - Unknown product or machine code -> reject, flag
// - Batch end before (or equal to) start -> reject, flag
// - Two batches overlap on the same machine -> allow, flag as info
func ValidateBatches(
	factoryID int,
	rows []RawBatchUsage,
	products map[string]int,
	machines map[string]MachineInfo,
) (clean []CleanBatchUsage, flags []QualityFlag, rejected int) {
	for _, r := range rows {
		prodID, prodOK := products[r.ProductCode]
		if !prodOK {
			rejected++
			ts := r.Start
			flags = append(flags, QualityFlag{
				FactoryID: factoryID,
				TS:        &ts,
				Kind:      "unknown_product",
				Detail:    fmt.Sprintf("Rejected batch %s: unknown product code %q", r.BatchCode, r.ProductCode),
			})
			continue
		}
		mach, machOK := machines[r.MachineCode]
		if !machOK {
			rejected++
			ts := r.Start
			flags = append(flags, QualityFlag{
				FactoryID: factoryID,
				TS:        &ts,
				Kind:      "unknown_machine",
				Detail:    fmt.Sprintf("Rejected batch %s: unknown machine code %q", r.BatchCode, r.MachineCode),
			})
			continue
		}
		if !r.End.After(r.Start) {
			rejected++
			ts := r.Start
			machID := mach.ID
			flags = append(flags, QualityFlag{
				FactoryID: factoryID,
				MachineID: &machID,
				TS:        &ts,
				Kind:      "invalid_batch_window",
				Detail:    fmt.Sprintf("Rejected batch %s: end (%s) is not after start (%s)", r.BatchCode, r.End.Format(time.RFC3339), r.Start.Format(time.RFC3339)),
			})
			continue
		}
		if r.Flexible {
			machID := mach.ID
			ts := r.Start
			if r.WindowStart == nil || r.WindowEnd == nil {
				rejected++
				flags = append(flags, QualityFlag{
					FactoryID: factoryID,
					MachineID: &machID,
					TS:        &ts,
					Kind:      "invalid_batch_window",
					Detail:    fmt.Sprintf("Rejected flexible batch %s: window_start and window_end are required", r.BatchCode),
				})
				continue
			}
			if !r.WindowEnd.After(*r.WindowStart) || r.End.Sub(r.Start) > r.WindowEnd.Sub(*r.WindowStart) {
				rejected++
				flags = append(flags, QualityFlag{
					FactoryID: factoryID,
					MachineID: &machID,
					TS:        &ts,
					Kind:      "invalid_batch_window",
					Detail: fmt.Sprintf("Rejected flexible batch %s: window [%s, %s] cannot contain batch duration %s",
						r.BatchCode, r.WindowStart.Format(time.RFC3339), r.WindowEnd.Format(time.RFC3339), r.End.Sub(r.Start)),
				})
				continue
			}
		}
		weight := r.Weight
		if weight <= 0 {
			weight = 1.0
		}
		clean = append(clean, CleanBatchUsage{
			BatchCode:   r.BatchCode,
			ProductID:   prodID,
			ProductCode: r.ProductCode,
			MachineID:   mach.ID,
			MachineCode: r.MachineCode,
			Start:       r.Start.UTC(),
			End:         r.End.UTC(),
			Quantity:    r.Quantity,
			Flexible:    r.Flexible,
			WindowStart: r.WindowStart,
			WindowEnd:   r.WindowEnd,
			Weight:      weight,
		})
	}

	// Detect overlapping batches on the same machine (allow + info flag)
	byMachine := map[int][]CleanBatchUsage{}
	for _, b := range clean {
		byMachine[b.MachineID] = append(byMachine[b.MachineID], b)
	}
	for machID, list := range byMachine {
		sort.Slice(list, func(i, j int) bool {
			return list[i].Start.Before(list[j].Start)
		})
		for i := 1; i < len(list); i++ {
			for j := 0; j < i; j++ {
				if list[i].Start.Before(list[j].End) {
					ts := list[i].Start
					idCopy := machID
					flags = append(flags, QualityFlag{
						FactoryID: factoryID,
						MachineID: &idCopy,
						TS:        &ts,
						Kind:      "batch_overlap_info",
						Detail:    fmt.Sprintf("Batches %s and %s overlap on machine %s; energy will be split by weight", list[j].BatchCode, list[i].BatchCode, list[i].MachineCode),
					})
				}
			}
		}
	}

	return clean, flags, rejected
}

func meterLabel(machineCode string) string {
	if machineCode == "" {
		return "factory-meter"
	}
	return machineCode
}

func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}
