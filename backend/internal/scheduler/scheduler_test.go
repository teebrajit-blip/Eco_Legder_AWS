package scheduler

import (
	"testing"
	"time"
)

func TestRecommend_ReservesRecommendedSlots(t *testing.T) {
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	mults := map[int]float64{}
	for h := 0; h < 24; h++ {
		if h >= 4 && h < 8 {
			mults[h] = 0.8
		} else {
			mults[h] = 1.2
		}
	}
	b1Start, b1End := base, base.Add(2*time.Hour)
	b2Start, b2End := base.Add(2*time.Hour), base.Add(4*time.Hour)
	winStart, winEnd := base, base.Add(8*time.Hour)

	batches := []FlexibleBatch{
		{
			BatchID: 1, BatchCode: "B1", MachineID: 1,
			CurrentStart: b1Start, CurrentEnd: b1End,
			WindowStart: winStart, WindowEnd: winEnd,
			EnergyKWh: 100, CurrentCO2e: 100,
		},
		{
			BatchID: 2, BatchCode: "B2", MachineID: 1,
			CurrentStart: b2Start, CurrentEnd: b2End,
			WindowStart: winStart, WindowEnd: winEnd,
			EnergyKWh: 100, CurrentCO2e: 100,
		},
	}
	bookings := []Booking{
		{BatchID: 1, MachineID: 1, Start: b1Start, End: b1End},
		{BatchID: 2, MachineID: 1, Start: b2Start, End: b2End},
	}

	recs := Recommend(batches, bookings, 0.7, mults)
	if len(recs) != 2 {
		t.Fatalf("expected 2 recommendations, got %d", len(recs))
	}
	s1, e1 := recs[0].SuggestedStart, recs[0].SuggestedStart.Add(2*time.Hour)
	s2, e2 := recs[1].SuggestedStart, recs[1].SuggestedStart.Add(2*time.Hour)
	if s1.Before(e2) && e1.After(s2) {
		t.Fatalf("recommended slots overlap: [%s,%s) and [%s,%s)", s1, e1, s2, e2)
	}
}
