package allocation

import (
	"fmt"
	"math"
	"sort"
	"time"
)

const (
	SliceDuration     = 15 * time.Minute
	DefaultLoadFactor = 0.70
	ConservationTol   = 1e-6
)

type Machine struct {
	ID             int
	Code           string
	RatedKW        float64
	HasEnergyMeter bool
	HasWaterMeter  bool
}

type Usage struct {
	BatchID   int
	MachineID int
	Start     time.Time
	End       time.Time
	Weight    float64
}

type ReadingKey struct {
	MachineID int // 0 = factory-level meter
	Resource  string
	TS        time.Time // slice_end
}

type Slice struct {
	BatchID    *int
	MachineID  *int
	Resource   string
	SliceStart time.Time
	SliceEnd   time.Time
	Amount     float64
	Category   string // batch | idle | overhead
	Level      string // measured | allocated | estimated
}

type Flag struct {
	MachineID *int
	TS        time.Time
	Kind      string
	Detail    string
}

type ConservationResult struct {
	Passed        bool    `json:"passed"`
	MaxDiff       float64 `json:"max_diff"`
	SlicesChecked int     `json:"slices_checked"`
}

type Output struct {
	Slices       []Slice
	Flags        []Flag
	Conservation ConservationResult
}

// Run executes the 15-minute time-slice allocation engine across [rangeStart, rangeEnd)
// for electricity, water, and gas, and performs the per-slice conservation check.
func Run(
	rangeStart, rangeEnd time.Time,
	machines map[int]Machine,
	usages []Usage,
	readings map[ReadingKey]float64,
	loadFactor float64,
) Output {
	if loadFactor <= 0 {
		loadFactor = DefaultLoadFactor
	}

	var out Output
	out.Conservation.Passed = true

	resources := []string{"electricity", "water", "gas"}

	// Deterministic machine iteration order (map iteration is randomized in Go).
	machineIDs := make([]int, 0, len(machines))
	for id := range machines {
		machineIDs = append(machineIDs, id)
	}
	sort.Ints(machineIDs)

	for sliceStart := rangeStart.UTC(); sliceStart.Before(rangeEnd.UTC()); sliceStart = sliceStart.Add(SliceDuration) {
		sliceEnd := sliceStart.Add(SliceDuration)

		// Find all usages overlapping this slice
		type activeUsage struct {
			u Usage
			f float64
		}
		var active []activeUsage
		byMachine := map[int][]activeUsage{}
		for _, u := range usages {
			f := overlapFraction(u.Start, u.End, sliceStart, sliceEnd)
			if f > 0 {
				au := activeUsage{u: u, f: f}
				active = append(active, au)
				byMachine[u.MachineID] = append(byMachine[u.MachineID], au)
			}
		}

		for _, res := range resources {
			var sliceEmitted []Slice
			var machineMeterSum float64
			meteredMachineIDs := map[int]bool{}

			// Level 1: metered machines (direct measurement)
			for _, mID := range machineIDs {
				m := machines[mID]
				isMetered := (res == "electricity" && m.HasEnergyMeter) || (res == "water" && m.HasWaterMeter)
				if !isMetered {
					continue
				}
				E, hasReading := readings[ReadingKey{MachineID: m.ID, Resource: res, TS: sliceEnd}]
				if !hasReading {
					continue
				}
				meteredMachineIDs[m.ID] = true
				machineMeterSum += E

				mUsages := byMachine[m.ID]
				var covSum float64
				var weightDenom float64
				for _, au := range mUsages {
					covSum += au.f
					weightDenom += au.u.Weight * au.f
				}
				coverage := math.Min(1.0, covSum)
				mID := m.ID

				idleAmt := E * (1.0 - coverage)
				if idleAmt > 0 {
					sliceEmitted = append(sliceEmitted, Slice{
						BatchID:    nil,
						MachineID:  &mID,
						Resource:   res,
						SliceStart: sliceStart,
						SliceEnd:   sliceEnd,
						Amount:     idleAmt,
						Category:   "idle",
						Level:      "measured",
					})
				}

				if coverage > 0 && weightDenom > 0 {
					for _, au := range mUsages {
						share := (au.u.Weight * au.f) / weightDenom
						amt := E * coverage * share
						bID := au.u.BatchID
						sliceEmitted = append(sliceEmitted, Slice{
							BatchID:    &bID,
							MachineID:  &mID,
							Resource:   res,
							SliceStart: sliceStart,
							SliceEnd:   sliceEnd,
							Amount:     amt,
							Category:   "batch",
							Level:      "measured",
						})
					}
				}
			}

			// Level 2: residual pool (factory meter - sum of machine meters)
			factoryVal, hasFactory := readings[ReadingKey{MachineID: 0, Resource: res, TS: sliceEnd}]
			var expectedTotal float64
			checkConservation := false

			if hasFactory {
				checkConservation = true
				R := factoryVal - machineMeterSum
				if R < -1e-9 {
					out.Flags = append(out.Flags, Flag{
						TS:     sliceEnd,
						Kind:   "negative_residual",
						Detail: fmt.Sprintf("Factory %s reading (%.4f) < sum of machine meters (%.4f); clamped residual to 0", res, factoryVal, machineMeterSum),
					})
					R = 0
					expectedTotal = machineMeterSum
				} else {
					if R < 0 {
						R = 0
					}
					expectedTotal = factoryVal
				}

				if R > 0 {
					if len(active) == 0 {
						sliceEmitted = append(sliceEmitted, Slice{
							BatchID:    nil,
							MachineID:  nil,
							Resource:   res,
							SliceStart: sliceStart,
							SliceEnd:   sliceEnd,
							Amount:     R,
							Category:   "overhead",
							Level:      "allocated",
						})
					} else {
						var wSum float64
						weights := make([]float64, len(active))
						for i, au := range active {
							var w float64
							if res == "electricity" {
								w = machines[au.u.MachineID].RatedKW * au.f
							} else {
								// Water and gas with only factory meter: allocate by machine-active time
								w = au.f
							}
							weights[i] = w
							wSum += w
						}
						if wSum > 0 {
							for i, au := range active {
								amt := R * (weights[i] / wSum)
								bID := au.u.BatchID
								mID := au.u.MachineID
								sliceEmitted = append(sliceEmitted, Slice{
									BatchID:    &bID,
									MachineID:  &mID,
									Resource:   res,
									SliceStart: sliceStart,
									SliceEnd:   sliceEnd,
									Amount:     amt,
									Category:   "batch",
									Level:      "allocated",
								})
							}
						} else {
							sliceEmitted = append(sliceEmitted, Slice{
								BatchID:    nil,
								MachineID:  nil,
								Resource:   res,
								SliceStart: sliceStart,
								SliceEnd:   sliceEnd,
								Amount:     R,
								Category:   "overhead",
								Level:      "allocated",
							})
						}
					}
				}
			} else {
				// No factory-level meter: if we have metered machines, check conservation against machineMeterSum.
				if len(meteredMachineIDs) > 0 {
					checkConservation = true
					expectedTotal = machineMeterSum
				}
				// For unmetered machines on electricity without factory meter, estimate via rated_kw * load_factor * f * 0.25h
				if res == "electricity" {
					for _, au := range active {
						if meteredMachineIDs[au.u.MachineID] {
							continue
						}
						m := machines[au.u.MachineID]
						est := m.RatedKW * loadFactor * au.f * 0.25
						bID := au.u.BatchID
						mID := au.u.MachineID
						sliceEmitted = append(sliceEmitted, Slice{
							BatchID:    &bID,
							MachineID:  &mID,
							Resource:   res,
							SliceStart: sliceStart,
							SliceEnd:   sliceEnd,
							Amount:     est,
							Category:   "batch",
							Level:      "estimated",
						})
					}
				}
			}

			if checkConservation {
				var sumEmitted float64
				for _, s := range sliceEmitted {
					if s.Level != "estimated" {
						sumEmitted += s.Amount
					}
				}
				diff := math.Abs(sumEmitted - expectedTotal)
				out.Conservation.SlicesChecked++
				if diff > out.Conservation.MaxDiff {
					out.Conservation.MaxDiff = diff
				}
				if diff > ConservationTol {
					out.Conservation.Passed = false
				}
			}

			out.Slices = append(out.Slices, sliceEmitted...)
		}
	}

	return out
}

func overlapFraction(aStart, aEnd, bStart, bEnd time.Time) float64 {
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
	return end.Sub(start).Minutes() / 15.0
}
