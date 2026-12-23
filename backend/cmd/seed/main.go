package main

import (
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"time"
)

type MachineSpec struct {
	Code    string
	RatedKW float64
	Metered bool
	IdleKW  float64
}

type ProductSpec struct {
	Code       string
	LoadFactor float64 // fraction of rated_kw
	WaterPerHr float64 // L/h base
	GasPerHr   float64 // m3/h base (mostly oven)
	UnitsPerHr float64
}

type BatchUsage struct {
	BatchCode   string
	ProductCode string
	MachineCode string
	Start       time.Time
	End         time.Time
	Quantity    int
	Flexible    bool
	WindowStart *time.Time
	WindowEnd   *time.Time
	Weight      float64
	AnomalyKind string // "", "long_runtime", "high_power", "idle_leak"
}

type ReadingRow struct {
	TS          time.Time
	MachineCode string
	Resource    string
	Value       float64
	Unit        string
}

type AnomalyLabel struct {
	BatchCode string `json:"batch_code"`
	Kind      string `json:"kind"`
	Reason    string `json:"reason"`
}

type LabelsFile struct {
	Seed              uint64         `json:"seed"`
	TotalBatches      int            `json:"total_batches"`
	InjectedAnomalies []AnomalyLabel `json:"injected_anomalies"`
	QualityIssues     []string       `json:"quality_issues"`
}

func main() {
	outDir := flag.String("out", filepath.Join("..", "data", "sample"), "output directory for generated CSVs and labels.json")
	flag.Parse()

	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		log.Fatalf("mkdir %s: %v", *outDir, err)
	}

	const seed1, seed2 uint64 = 20261201, 424242
	rng := rand.New(rand.NewPCG(seed1, seed2))

	machines := []MachineSpec{
		{Code: "M1", RatedKW: 30.0, Metered: true, IdleKW: 1.5},
		{Code: "M2", RatedKW: 45.0, Metered: true, IdleKW: 2.25},
		{Code: "M3", RatedKW: 12.0, Metered: false, IdleKW: 0.6},
	}

	products := []ProductSpec{
		{Code: "WIDGET-A", LoadFactor: 0.72, WaterPerHr: 120, GasPerHr: 1.2, UnitsPerHr: 180},
		{Code: "WIDGET-B", LoadFactor: 0.80, WaterPerHr: 150, GasPerHr: 2.0, UnitsPerHr: 140},
		{Code: "GASKET-C", LoadFactor: 0.62, WaterPerHr: 95, GasPerHr: 0.8, UnitsPerHr: 240},
		{Code: "HOUSING-D", LoadFactor: 0.85, WaterPerHr: 180, GasPerHr: 2.5, UnitsPerHr: 110},
	}
	prodMap := map[string]ProductSpec{}
	for _, p := range products {
		prodMap[p.Code] = p
	}
	machMap := map[string]MachineSpec{}
	for _, m := range machines {
		machMap[m.Code] = m
	}

	startDay := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	numDays := 15
	endDay := startDay.Add(time.Duration(numDays) * 24 * time.Hour)

	var usages []BatchUsage
	batchCounter := 0

	// Generate 2-4 batches per day per machine (~180-220 batches)
	for d := 0; d < numDays; d++ {
		dayStart := startDay.Add(time.Duration(d) * 24 * time.Hour)
		for _, m := range machines {
			batchesToday := 2 + rng.IntN(3) // 2, 3, or 4
			// Spread slots across 06:00 - 22:00
			slotStarts := []int{6*60 + rng.IntN(4)*15, 10*60 + rng.IntN(4)*15, 14*60 + rng.IntN(4)*15, 18*60 + rng.IntN(4)*15}
			for b := 0; b < batchesToday; b++ {
				batchCounter++
				bCode := fmt.Sprintf("B%04d", batchCounter)
				p := products[rng.IntN(len(products))]

				durMins := (4 + rng.IntN(5)) * 30 // 2.0h to 4.0h in 30m steps
				bStart := dayStart.Add(time.Duration(slotStarts[b]) * time.Minute)
				// Occasionally overlap slightly on purpose (~8% chance)
				if b > 0 && rng.Float64() < 0.08 {
					bStart = bStart.Add(-30 * time.Minute)
				}
				bEnd := bStart.Add(time.Duration(durMins) * time.Minute)
				if bEnd.After(endDay) {
					bEnd = endDay
				}
				if !bEnd.After(bStart) {
					continue
				}

				qty := int(math.Round(p.UnitsPerHr * (float64(durMins) / 60.0) * (0.95 + rng.Float64()*0.10)))
				if qty < 20 {
					qty = 20
				}

				flexible := rng.Float64() < 0.25
				var winStart, winEnd *time.Time
				if flexible {
					ws := dayStart.Add(6 * time.Hour)
					we := dayStart.Add(22 * time.Hour)
					if bStart.Before(ws) {
						ws = bStart
					}
					if bEnd.After(we) {
						we = bEnd
					}
					winStart = &ws
					winEnd = &we
				}

				usages = append(usages, BatchUsage{
					BatchCode:   bCode,
					ProductCode: p.Code,
					MachineCode: m.Code,
					Start:       bStart,
					End:         bEnd,
					Quantity:    qty,
					Flexible:    flexible,
					WindowStart: winStart,
					WindowEnd:   winEnd,
					Weight:      1.0,
				})
			}
		}
	}

	// Inject 6 anomalies on metered machines (M1, M2) in days 3..13 so baseline has plenty of clean data
	var candidates []int
	for i, u := range usages {
		if (u.MachineCode == "M1" || u.MachineCode == "M2") && u.Start.Day() >= 3 && u.Start.Day() <= 13 {
			candidates = append(candidates, i)
		}
	}
	// Pick 6 spaced-out candidates
	step := len(candidates) / 6
	if step < 1 {
		step = 1
	}
	var anomalyLabels []AnomalyLabel
	anomalyKinds := []string{"long_runtime", "long_runtime", "high_power", "high_power", "idle_leak", "idle_leak"}
	for k := 0; k < 6 && k*step < len(candidates); k++ {
		idx := candidates[k*step]
		kind := anomalyKinds[k]
		usages[idx].AnomalyKind = kind
		switch kind {
		case "long_runtime":
			// Double duration for same quantity, and still draw extra power
			dur := usages[idx].End.Sub(usages[idx].Start)
			usages[idx].End = usages[idx].Start.Add(dur * 2)
			usages[idx].Flexible = false
			usages[idx].WindowStart = nil
			usages[idx].WindowEnd = nil
			anomalyLabels = append(anomalyLabels, AnomalyLabel{
				BatchCode: usages[idx].BatchCode,
				Kind:      kind,
				Reason:    "Runtime per unit ~2x baseline with elevated energy draw",
			})
		case "high_power":
			anomalyLabels = append(anomalyLabels, AnomalyLabel{
				BatchCode: usages[idx].BatchCode,
				Kind:      kind,
				Reason:    "Average power ~1.85x rated product load",
			})
		case "idle_leak":
			anomalyLabels = append(anomalyLabels, AnomalyLabel{
				BatchCode: usages[idx].BatchCode,
				Kind:      kind,
				Reason:    "High idle leak in the hour before batch + elevated draw",
			})
		}
	}

	// Build 15-minute readings from startDay+15m to endDay
	var readings []ReadingRow
	const baseloadKW = 8.0

	for ts := startDay.Add(15 * time.Minute); !ts.After(endDay); ts = ts.Add(15 * time.Minute) {
		sliceStart := ts.Add(-15 * time.Minute)
		sliceEnd := ts

		machineEnergy := map[string]float64{}
		totalWaterL := 25.0 * 0.25 // base plant water 25 L/h -> 6.25 L per 15m
		totalGasM3 := 0.2 * 0.25   // base pilot gas

		for _, m := range machines {
			var activeUsages []BatchUsage
			var overlapSum float64
			for _, u := range usages {
				if u.MachineCode != m.Code {
					continue
				}
				ov := overlapMinutes(u.Start, u.End, sliceStart, sliceEnd)
				if ov > 0 {
					activeUsages = append(activeUsages, u)
					overlapSum += ov / 15.0
				}
			}
			coverage := math.Min(1.0, overlapSum)

			// Check if an idle_leak batch starts within the next 60 minutes on this machine
			idleLeakBoost := 1.0
			for _, u := range usages {
				if u.MachineCode == m.Code && u.AnomalyKind == "idle_leak" {
					if !sliceStart.Before(u.Start.Add(-60*time.Minute)) && sliceEnd.Before(u.Start.Add(1*time.Minute)) {
						idleLeakBoost = 6.0
					}
				}
			}

			idleKWh := m.IdleKW * idleLeakBoost * (1.0 - coverage) * 0.25

			activeKWh := 0.0
			if len(activeUsages) > 0 {
				var powerSum float64
				for _, u := range activeUsages {
					p := prodMap[u.ProductCode]
					noise := 0.95 + rng.Float64()*0.10 // +/- 5%
					mult := 1.0
					if u.AnomalyKind == "high_power" {
						mult = 1.85
					} else if u.AnomalyKind == "long_runtime" {
						mult = 1.45
					} else if u.AnomalyKind == "idle_leak" {
						mult = 1.65
					}
					ovFrac := overlapMinutes(u.Start, u.End, sliceStart, sliceEnd) / 15.0
					powerSum += m.RatedKW * p.LoadFactor * noise * mult * ovFrac
					totalWaterL += p.WaterPerHr * 0.25 * ovFrac * (0.95 + rng.Float64()*0.10) * mult
					totalGasM3 += p.GasPerHr * 0.25 * ovFrac * (0.95 + rng.Float64()*0.10)
				}
				activeKWh = powerSum * 0.25
			}
			machineEnergy[m.Code] = round4(activeKWh + idleKWh)
		}

		// Emit M1 and M2 metered electricity
		readings = append(readings, ReadingRow{TS: ts, MachineCode: "M1", Resource: "electricity", Value: machineEnergy["M1"], Unit: "kWh"})
		readings = append(readings, ReadingRow{TS: ts, MachineCode: "M2", Resource: "electricity", Value: machineEnergy["M2"], Unit: "kWh"})

		// Factory electricity = M1 + M2 + M3 + baseload (8 kW * 0.25h = 2.0 kWh +/- 3% noise)
		baseloadKWh := baseloadKW * 0.25 * (0.97 + rng.Float64()*0.06)
		factoryKWh := round4(machineEnergy["M1"] + machineEnergy["M2"] + machineEnergy["M3"] + baseloadKWh)
		readings = append(readings, ReadingRow{TS: ts, MachineCode: "", Resource: "electricity", Value: factoryKWh, Unit: "kWh"})

		// Factory water & gas
		readings = append(readings, ReadingRow{TS: ts, MachineCode: "", Resource: "water", Value: round4(totalWaterL), Unit: "L"})
		readings = append(readings, ReadingRow{TS: ts, MachineCode: "", Resource: "gas", Value: round4(totalGasM3), Unit: "m3"})
	}

	// Inject quality issues deterministically:
	// 1. Missing intervals: remove 3 intervals from M1 electricity on day 2
	// 2. Duplicate reading: duplicate one M2 reading with slightly different value
	// 3. Negative value: one negative reading on M1
	// 4. Unit mismatch: one M1 reading in Wh instead of kWh
	var qualityNotes []string
	var filtered []ReadingRow
	missingCount := 0
	missTargets := map[string]bool{
		"2026-12-02T10:15:00Z": true,
		"2026-12-02T10:30:00Z": true,
		"2026-12-02T10:45:00Z": true,
	}
	dupAdded := false
	negAdded := false
	unitAdded := false

	for _, r := range readings {
		tsStr := r.TS.Format(time.RFC3339)
		if r.MachineCode == "M1" && r.Resource == "electricity" && missTargets[tsStr] {
			missingCount++
			continue
		}
		if !unitAdded && r.MachineCode == "M1" && r.Resource == "electricity" && tsStr == "2026-12-04T09:15:00Z" {
			r.Value = round4(r.Value * 1000.0)
			r.Unit = "Wh"
			unitAdded = true
			qualityNotes = append(qualityNotes, "Unit mismatch (Wh instead of kWh) on M1 at 2026-12-04T09:15:00Z")
		}
		filtered = append(filtered, r)
		if !dupAdded && r.MachineCode == "M2" && r.Resource == "electricity" && tsStr == "2026-12-03T11:00:00Z" {
			dup := r
			dup.Value = round4(r.Value + 0.12)
			filtered = append(filtered, dup)
			dupAdded = true
			qualityNotes = append(qualityNotes, "Duplicate reading on M2 at 2026-12-03T11:00:00Z")
		}
		if !negAdded && r.MachineCode == "M1" && r.Resource == "electricity" && tsStr == "2026-12-05T14:00:00Z" {
			neg := r
			neg.TS = r.TS.Add(15 * time.Minute)
			// Actually place negative on a separate unused timestamp or replace? Let's replace 14:15:00Z? No, if we inject a negative row at 14:15:00Z, it gets rejected and flagged!
			// Let's put a negative row at 2026-12-05T14:00:00Z by modifying a copy? Better: emit a negative row for M1 water or M1 electricity at a timestamp that wasn't already emitted, or emit before the real one?
			// Wait: if we emit negative value for M1 electricity at 2026-12-05T14:00:00Z, it gets rejected, leaving a gap if there's no valid row. If we put a valid row AND a negative row, or put negative on M1 at 2026-12-05T14:00:00Z and let missing-interval interpolation fill it, both rules trigger cleanly! Let's add a negative reading for M1 at 2026-12-05T14:00:00Z by replacing that row with -5.20.
			filtered[len(filtered)-1].Value = -5.20
			negAdded = true
			qualityNotes = append(qualityNotes, "Negative value (-5.20 kWh) on M1 at 2026-12-05T14:00:00Z")
		}
	}
	qualityNotes = append(qualityNotes, fmt.Sprintf("Missing %d intervals on M1 on 2026-12-02", missingCount))

	// Sort batches by start time
	sort.Slice(usages, func(i, j int) bool {
		return usages[i].Start.Before(usages[j].Start)
	})

	// Write batches.csv
	batchesPath := filepath.Join(*outDir, "batches.csv")
	bf, err := os.Create(batchesPath)
	if err != nil {
		log.Fatalf("create batches.csv: %v", err)
	}
	bw := csv.NewWriter(bf)
	_ = bw.Write([]string{"batch_code", "product_code", "machine_code", "start", "end", "quantity", "flexible", "window_start", "window_end", "weight"})
	for _, u := range usages {
		ws, we := "", ""
		if u.WindowStart != nil {
			ws = u.WindowStart.Format(time.RFC3339)
		}
		if u.WindowEnd != nil {
			we = u.WindowEnd.Format(time.RFC3339)
		}
		_ = bw.Write([]string{
			u.BatchCode,
			u.ProductCode,
			u.MachineCode,
			u.Start.Format(time.RFC3339),
			u.End.Format(time.RFC3339),
			fmt.Sprintf("%d", u.Quantity),
			fmt.Sprintf("%t", u.Flexible),
			ws,
			we,
			fmt.Sprintf("%.2f", u.Weight),
		})
	}
	bw.Flush()
	_ = bf.Close()

	// Write readings.csv
	readingsPath := filepath.Join(*outDir, "readings.csv")
	rf, err := os.Create(readingsPath)
	if err != nil {
		log.Fatalf("create readings.csv: %v", err)
	}
	rw := csv.NewWriter(rf)
	_ = rw.Write([]string{"ts", "machine_code", "resource", "value", "unit"})
	for _, r := range filtered {
		_ = rw.Write([]string{
			r.TS.Format(time.RFC3339),
			r.MachineCode,
			r.Resource,
			fmt.Sprintf("%.4f", r.Value),
			r.Unit,
		})
	}
	rw.Flush()
	_ = rf.Close()

	// Write labels.json
	labelsPath := filepath.Join(*outDir, "labels.json")
	lf, err := os.Create(labelsPath)
	if err != nil {
		log.Fatalf("create labels.json: %v", err)
	}
	enc := json.NewEncoder(lf)
	enc.SetIndent("", "  ")
	_ = enc.Encode(LabelsFile{
		Seed:              seed1,
		TotalBatches:      len(usages),
		InjectedAnomalies: anomalyLabels,
		QualityIssues:     qualityNotes,
	})
	_ = lf.Close()

	fmt.Printf("Generated %d batches, %d readings, %d anomalies -> %s\n",
		len(usages), len(filtered), len(anomalyLabels), *outDir)
}

func overlapMinutes(aStart, aEnd, bStart, bEnd time.Time) float64 {
	start := aStart
	if bStart.After(start) {
		start = bStart
	}
	end := aEnd
	if bEnd.Before(end) {
		end = bEnd
	}
	if !end.After(start) {
		return 0
	}
	return end.Sub(start).Minutes()
}

func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}
