package validate

import (
	"testing"
	"time"
)

func TestValidateBatches_FlexibleWindowRules(t *testing.T) {
	machines := map[string]MachineInfo{"M1": {ID: 1, Code: "M1", RatedKW: 30}}
	products := map[string]int{"WIDGET-A": 1}
	t0 := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	tooShortEnd := t0.Add(30 * time.Minute)
	validEnd := t0.Add(4 * time.Hour)

	rows := []RawBatchUsage{
		{BatchCode: "NO-WINDOW", ProductCode: "WIDGET-A", MachineCode: "M1", Start: t0, End: t0.Add(2 * time.Hour), Quantity: 10, Flexible: true, Weight: 1},
		{BatchCode: "SHORT-WINDOW", ProductCode: "WIDGET-A", MachineCode: "M1", Start: t0, End: t0.Add(2 * time.Hour), Quantity: 10, Flexible: true, WindowStart: &t0, WindowEnd: &tooShortEnd, Weight: 1},
		{BatchCode: "VALID", ProductCode: "WIDGET-A", MachineCode: "M1", Start: t0, End: t0.Add(2 * time.Hour), Quantity: 10, Flexible: true, WindowStart: &t0, WindowEnd: &validEnd, Weight: 1},
	}
	clean, flags, rejected := ValidateBatches(1, rows, products, machines)
	if rejected != 2 {
		t.Fatalf("expected 2 rejected batches, got %d (flags=%v)", rejected, flags)
	}
	if len(clean) != 1 || clean[0].BatchCode != "VALID" {
		t.Fatalf("expected only VALID batch, got %+v", clean)
	}
}

func TestValidateBatches_DetectsNonAdjacentOverlap(t *testing.T) {
	machines := map[string]MachineInfo{"M1": {ID: 1, Code: "M1", RatedKW: 30}}
	products := map[string]int{"WIDGET-A": 1}
	t0 := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	rows := []RawBatchUsage{
		{BatchCode: "LONG", ProductCode: "WIDGET-A", MachineCode: "M1", Start: t0, End: t0.Add(10 * time.Hour), Quantity: 10, Weight: 1},
		{BatchCode: "MIDDLE", ProductCode: "WIDGET-A", MachineCode: "M1", Start: t0.Add(time.Hour), End: t0.Add(2 * time.Hour), Quantity: 10, Weight: 1},
		{BatchCode: "LATE", ProductCode: "WIDGET-A", MachineCode: "M1", Start: t0.Add(3 * time.Hour), End: t0.Add(4 * time.Hour), Quantity: 10, Weight: 1},
	}
	_, flags, rejected := ValidateBatches(1, rows, products, machines)
	if rejected != 0 {
		t.Fatalf("unexpected rejections: %d", rejected)
	}
	overlaps := 0
	for _, f := range flags {
		if f.Kind == "batch_overlap_info" {
			overlaps++
		}
	}
	// LONG overlaps MIDDLE and LATE; MIDDLE and LATE do not overlap each other.
	if overlaps != 2 {
		t.Fatalf("expected 2 overlap flags, got %d: %+v", overlaps, flags)
	}
}
