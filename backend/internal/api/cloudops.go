package api

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"ecoledger/backend/internal/allocation"
	"ecoledger/backend/internal/analytics"
	"ecoledger/backend/internal/cloudops"
	"ecoledger/backend/internal/footprint"
	"ecoledger/backend/internal/scheduler"
)

// archiveUpload writes the raw uploaded CSV bytes to S3 for auditability.
// Failures are logged and never fail the upload request.
func (s *Server) archiveUpload(ctx context.Context, kind, filename string, data []byte) {
	if s.Ops == nil {
		return
	}
	safe := sanitizeFilename(filename)
	if safe == "" {
		safe = kind + ".csv"
	}
	stamp := time.Now().UTC().Format("2006/01/02/150405.000Z")
	key := fmt.Sprintf("uploads/%s/%s-%s", kind, stamp, safe)
	if err := s.Ops.ArchiveBytes(ctx, key, "text/csv", data); err != nil {
		log.Printf("cloudops: archive %s upload: %v", kind, err)
	}
}

// recordRunCloudOps archives a run manifest to S3, publishes an SNS alert when
// the run fails conservation or finds high-severity anomalies, and emits
// CloudWatch custom metrics. Every step is best-effort and never blocks the run.
func (s *Server) recordRunCloudOps(
	ctx context.Context,
	runID int,
	methodVersion string,
	from, to time.Time,
	prevHash, runHash string,
	conservation allocation.ConservationResult,
	footprints []footprint.BatchFootprint,
	anomalies []analytics.Anomaly,
	recs []scheduler.Recommendation,
) {
	if s.Ops == nil || !s.Ops.Enabled() {
		return
	}

	highSeverity := 0
	for _, a := range anomalies {
		if strings.EqualFold(a.Severity, "high") {
			highSeverity++
		}
	}
	var totalEnergy, totalWater, totalGas, totalCO2e float64
	batches := make([]map[string]any, 0, len(footprints))
	for _, fp := range footprints {
		totalEnergy += fp.EnergyKWh
		totalWater += fp.WaterL
		totalGas += fp.GasM3
		totalCO2e += fp.CO2eKG
		batches = append(batches, map[string]any{
			"batch_id":        fp.BatchID,
			"energy_kwh":      fp.EnergyKWh,
			"water_l":         fp.WaterL,
			"gas_m3":          fp.GasM3,
			"co2e_kg":         fp.CO2eKG,
			"energy_per_unit": fp.EnergyPerUnit,
			"water_per_unit":  fp.WaterPerUnit,
			"co2e_per_unit":   fp.CO2ePerUnit,
			"measured_share":  fp.MeasuredShare,
		})
	}

	// Run manifest -> S3 (append-only audit record of the chain digest and totals).
	manifest := map[string]any{
		"archived_at":         time.Now().UTC().Format(time.RFC3339),
		"run_id":              runID,
		"method_version":      methodVersion,
		"range_start":         from.UTC().Format(time.RFC3339),
		"range_end":           to.UTC().Format(time.RFC3339),
		"prev_hash":           prevHash,
		"run_hash":            runHash,
		"conservation":        conservation,
		"batches_computed":    len(footprints),
		"anomalies_found":     len(anomalies),
		"high_severity_count": highSeverity,
		"recommendations":     len(recs),
		"total_energy_kwh":    totalEnergy,
		"total_water_l":       totalWater,
		"total_gas_m3":        totalGas,
		"total_co2e_kg":       totalCO2e,
		"batches":             batches,
	}
	if err := s.Ops.ArchiveJSON(ctx, fmt.Sprintf("runs/run-%06d.json", runID), manifest); err != nil {
		log.Printf("cloudops: archive run manifest: %v", err)
	}

	// Alert on failed conservation or high-severity anomalies.
	if !conservation.Passed || highSeverity > 0 {
		subject := fmt.Sprintf("EcoLedger AWS run #%d: %d high-severity anomalies", runID, highSeverity)
		if !conservation.Passed {
			subject = fmt.Sprintf("EcoLedger AWS run #%d: conservation check failed", runID)
		}
		message := fmt.Sprintf(
			"EcoLedger AWS calculation run #%d\n"+
				"Range: %s to %s\n"+
				"Conservation passed: %v (max diff %.6g)\n"+
				"Batches computed: %d\n"+
				"Anomalies: %d (high severity: %d)\n"+
				"Recommendations: %d\n"+
				"Total energy: %.2f kWh\n"+
				"Total water: %.2f L\n"+
				"Total CO2e: %.2f kgCO2e\n"+
				"Run hash: %s\n",
			runID,
			from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339),
			conservation.Passed, conservation.MaxDiff,
			len(footprints), len(anomalies), highSeverity, len(recs),
			totalEnergy, totalWater, totalCO2e, runHash,
		)
		if err := s.Ops.Notify(ctx, subject, message); err != nil {
			log.Printf("cloudops: publish SNS alert: %v", err)
		}
	}

	// CloudWatch custom metrics.
	conservationMetric := 0.0
	if conservation.Passed {
		conservationMetric = 1
	}
	metrics := []cloudops.Metric{
		{Name: "RunCompleted", Value: 1, Unit: "Count"},
		{Name: "BatchesComputed", Value: float64(len(footprints)), Unit: "Count"},
		{Name: "AnomaliesFound", Value: float64(len(anomalies)), Unit: "Count"},
		{Name: "HighSeverityAnomalies", Value: float64(highSeverity), Unit: "Count"},
		{Name: "Recommendations", Value: float64(len(recs)), Unit: "Count"},
		{Name: "ConservationPassed", Value: conservationMetric, Unit: "None"},
		{Name: "TotalEnergyKWh", Value: totalEnergy, Unit: "None"},
		{Name: "TotalWaterL", Value: totalWater, Unit: "None"},
		{Name: "TotalCO2eKg", Value: totalCO2e, Unit: "None"},
	}
	if err := s.Ops.PutMetrics(ctx, metrics); err != nil {
		log.Printf("cloudops: publish CloudWatch metrics: %v", err)
	}
}

func sanitizeFilename(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	name = strings.ReplaceAll(name, "\\", "/")
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	name = strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			return r
		}
		return '_'
	}, name)
	if len(name) > 120 {
		name = name[len(name)-120:]
	}
	return name
}
