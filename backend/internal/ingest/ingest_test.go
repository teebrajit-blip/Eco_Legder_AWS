package ingest

import (
	"strings"
	"testing"
)

func TestParseBatchesCSV_InvalidWindowReturnsError(t *testing.T) {
	csv := "batch_code,product_code,machine_code,start,end,quantity,flexible,window_start,window_end,weight\n" +
		"B1,WIDGET-A,M1,2026-12-01T08:00:00Z,2026-12-01T10:00:00Z,10,true,not-a-date,2026-12-01T12:00:00Z,1\n"
	_, err := ParseBatchesCSV(strings.NewReader(csv))
	if err == nil {
		t.Fatal("expected error for invalid window_start, got nil")
	}
	if !strings.Contains(err.Error(), "window_start") {
		t.Fatalf("expected window_start error, got: %v", err)
	}
}
