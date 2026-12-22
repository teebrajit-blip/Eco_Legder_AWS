package advisor

import (
	"context"
	"strings"
	"testing"
)

func TestLocalBriefingWithoutRun(t *testing.T) {
	out := LocalBriefing(Snapshot{HasRun: false}, "What happened?")
	if !strings.Contains(out, "No completed calculation run") {
		t.Fatalf("expected guidance about missing run, got %q", out)
	}
}

func TestLocalBriefingWithRun(t *testing.T) {
	s := Snapshot{
		HasRun:             true,
		RunID:              7,
		MethodVersion:      "v1",
		ConservationPassed: true,
		BatchCount:         2,
		TotalEnergyKWh:     100,
		TotalWaterL:        500,
		TotalGasM3:         4,
		TotalCO2eKG:        75,
		TotalUnits:         50,
		AvgMeasuredShare:   0.8,
		AnomalyCount:       1,
		Anomalies: []AnomalyBrief{
			{BatchCode: "B0002", ProductCode: "WIDGET-A", Metric: "energy_kwh", Expected: 40, Actual: 60, ZScore: 3.1, Severity: "high", Summary: "higher than baseline"},
		},
		RecommendationCount: 1,
		Recommendations: []RecommendationBrief{
			{BatchCode: "B0003", ProductCode: "WIDGET-B", SuggestedStart: "2026-12-01T02:00:00Z", SavingCO2eKG: 5.5, SavingLow: 4.9, SavingHigh: 6.1},
		},
		IdleByMachine: []IdleMachine{
			{Machine: "M1", IdleKWh: 30, TotalKWh: 100, IdleShare: 0.3},
		},
		Products: []ProductBrief{
			{ProductCode: "WIDGET-A", ProductName: "Widget A", BatchCount: 1, EnergyPerUnit: 2, CO2ePerUnit: 1.4},
		},
	}
	out := LocalBriefing(s, "Where is the biggest issue?")
	checks := []string{"run #7", "100.0 kWh", "75.0 kgCO", "B0002", "B0003", "30.0 of 100.0 kWh", "WIDGET-A", "Question received"}
	for _, want := range checks {
		if !strings.Contains(out, want) {
			t.Errorf("briefing missing %q:\n%s", want, out)
		}
	}
}

func TestAdvisorFallsBackToLocalWhenNotConfigured(t *testing.T) {
	a := &Advisor{}
	if a.Enabled() {
		t.Fatal("zero-value advisor should not be enabled")
	}
	ans := a.Ask(context.Background(), "hello", Snapshot{HasRun: false})
	if ans.Source != "local" {
		t.Fatalf("expected local source, got %q", ans.Source)
	}
	if ans.Text == "" {
		t.Fatal("expected non-empty answer")
	}
}

func TestNilAdvisorAskIsSafe(t *testing.T) {
	var a *Advisor
	ans := a.Ask(context.Background(), "", Snapshot{HasRun: false})
	if ans.Source != "local" || ans.Text == "" {
		t.Fatalf("unexpected answer from nil advisor: %+v", ans)
	}
}
