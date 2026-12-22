package scheduler

import (
	"fmt"
	"math"
	"time"
)

type FlexibleBatch struct {
	BatchID      int
	BatchCode    string
	MachineID    int
	CurrentStart time.Time
	CurrentEnd   time.Time
	WindowStart  time.Time
	WindowEnd    time.Time
	EnergyKWh    float64
	CurrentCO2e  float64
}

type Booking struct {
	BatchID   int
	MachineID int
	Start     time.Time
	End       time.Time
}

type Recommendation struct {
	BatchID        int
	CurrentStart   time.Time
	SuggestedStart time.Time
	EnergyKWh      float64
	SavingCO2eKG   float64
	SavingLow      float64
	SavingHigh     float64
	Note           string
}

type WhatIfResult struct {
	BatchID       int     `json:"batch_id"`
	CurrentStart  string  `json:"current_start"`
	ProposedStart string  `json:"proposed_start"`
	CurrentCO2e   float64 `json:"current_co2e_kg"`
	ProposedCO2e  float64 `json:"proposed_co2e_kg"`
	SavingCO2e    float64 `json:"saving_co2e_kg"`
	SavingPct     float64 `json:"saving_pct"`
	Conflict      bool    `json:"conflict"`
	OutsideWindow bool    `json:"outside_window"`
}

// ComputeCO2eForStart computes electric CO2e for shifting a batch to proposedStart
// using 15-minute slices and hourly grid intensity multipliers.
func ComputeCO2eForStart(
	avgPowerKW float64,
	duration time.Duration,
	proposedStart time.Time,
	efGrid float64,
	hourlyMultipliers map[int]float64,
	multScale float64,
) float64 {
	if duration <= 0 || avgPowerKW <= 0 {
		return 0
	}
	end := proposedStart.Add(duration)
	var total float64
	for s := proposedStart.UTC(); s.Before(end.UTC()); s = s.Add(15 * time.Minute) {
		sliceEnd := s.Add(15 * time.Minute)
		if sliceEnd.After(end) {
			sliceEnd = end
		}
		hours := sliceEnd.Sub(s).Hours()
		mult := 1.0
		if m, ok := hourlyMultipliers[sliceEnd.UTC().Hour()]; ok {
			mult = m * multScale
		}
		total += avgPowerKW * hours * efGrid * mult
	}
	return total
}

// HasConflict checks whether machineID has another batch overlapping [start, end).
func HasConflict(batchID, machineID int, start, end time.Time, bookings []Booking) bool {
	for _, b := range bookings {
		if b.BatchID == batchID || b.MachineID != machineID {
			continue
		}
		if start.Before(b.End) && end.After(b.Start) {
			return true
		}
	}
	return false
}

// Recommend evaluates all flexible batches in 30-minute steps across their windows
// and emits recommendations when savings >= 2% of the batch footprint.
func Recommend(
	batches []FlexibleBatch,
	bookings []Booking,
	efGrid float64,
	hourlyMultipliers map[int]float64,
) []Recommendation {
	var recs []Recommendation

	for _, b := range batches {
		dur := b.CurrentEnd.Sub(b.CurrentStart)
		if dur <= 0 || b.EnergyKWh <= 0 {
			continue
		}
		avgPower := b.EnergyKWh / dur.Hours()
		curElecCO2e := ComputeCO2eForStart(avgPower, dur, b.CurrentStart, efGrid, hourlyMultipliers, 1.0)

		bestStart := b.CurrentStart
		bestCO2e := curElecCO2e

		latestStart := b.WindowEnd.Add(-dur)
		for cand := b.WindowStart.UTC(); !cand.After(latestStart.UTC()); cand = cand.Add(30 * time.Minute) {
			if HasConflict(b.BatchID, b.MachineID, cand, cand.Add(dur), bookings) {
				continue
			}
			c := ComputeCO2eForStart(avgPower, dur, cand, efGrid, hourlyMultipliers, 1.0)
			if c < bestCO2e {
				bestCO2e = c
				bestStart = cand
			}
		}

		saving := curElecCO2e - bestCO2e
		threshold := 0.02 * b.CurrentCO2e
		if b.CurrentCO2e <= 0 {
			threshold = 0.02 * curElecCO2e
		}
		if saving < threshold || saving <= 0 {
			continue
		}

		// Sensitivity range with multiplier +/- 10%
		low := ComputeCO2eForStart(avgPower, dur, b.CurrentStart, efGrid, hourlyMultipliers, 0.90) -
			ComputeCO2eForStart(avgPower, dur, bestStart, efGrid, hourlyMultipliers, 0.90)
		high := ComputeCO2eForStart(avgPower, dur, b.CurrentStart, efGrid, hourlyMultipliers, 1.10) -
			ComputeCO2eForStart(avgPower, dur, bestStart, efGrid, hourlyMultipliers, 1.10)
		if low > high {
			low, high = high, low
		}

		recs = append(recs, Recommendation{
			BatchID:        b.BatchID,
			CurrentStart:   b.CurrentStart,
			SuggestedStart: bestStart,
			EnergyKWh:      b.EnergyKWh,
			SavingCO2eKG:   math.Round(saving*10000) / 10000,
			SavingLow:      math.Round(low*10000) / 10000,
			SavingHigh:     math.Round(high*10000) / 10000,
			Note:           fmt.Sprintf("Shift to %s UTC (lower grid intensity window, illustrative profile)", bestStart.UTC().Format("15:04")),
		})
		// Reserve the recommended slot so later batches on the same machine do not
		// get recommended into an overlapping time.
		bookings = append(bookings, Booking{
			BatchID:   b.BatchID,
			MachineID: b.MachineID,
			Start:     bestStart,
			End:       bestStart.Add(dur),
		})
	}
	return recs
}
