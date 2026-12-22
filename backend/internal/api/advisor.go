package api

import (
	"context"
	"strings"
	"time"

	"ecoledger/backend/internal/advisor"

	"github.com/gin-gonic/gin"
)

// handleAdvisor answers a natural-language question about the latest run using
// Amazon Bedrock when configured, with a deterministic local fallback.
func (s *Server) handleAdvisor(c *gin.Context) {
	var req struct {
		Question string `json:"question"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(400, gin.H{"error": "invalid request body"})
		return
	}
	question := strings.TrimSpace(req.Question)
	if len(question) > 1000 {
		c.JSON(400, gin.H{"error": "question must be 1000 characters or fewer"})
		return
	}

	// The request may be cancelled by the client; give Bedrock a bounded budget.
	ctx, cancel := context.WithTimeout(c.Request.Context(), 45*time.Second)
	defer cancel()

	snapshot, err := s.buildAdvisorSnapshot(ctx)
	if err != nil {
		c.JSON(500, gin.H{"error": "could not load latest run for advisor"})
		return
	}
	answer := s.Advisor.Ask(ctx, question, snapshot)
	c.JSON(200, gin.H{
		"answer": answer.Text,
		"source": answer.Source,
		"model":  answer.Model,
		"region": answer.Region,
		"notice": answer.Notice,
		"run_id": snapshot.RunID,
	})
}

func (s *Server) buildAdvisorSnapshot(ctx context.Context) (advisor.Snapshot, error) {
	var snap advisor.Snapshot
	runID, err := s.latestRunID(ctx)
	if err != nil {
		// No completed run yet; advisor can explain what to do next.
		return snap, nil
	}
	snap.HasRun = true
	snap.RunID = runID

	var startedAt time.Time
	var rangeStart, rangeEnd time.Time
	var hash string
	if err := s.Store.Pool.QueryRow(ctx, `
		SELECT method_version, range_start, range_end, COALESCE(hash, ''), COALESCE(conservation_passed, true), started_at
		FROM calculation_runs WHERE id = $1`, runID).Scan(
		&snap.MethodVersion, &rangeStart, &rangeEnd, &hash, &snap.ConservationPassed, &startedAt,
	); err != nil {
		return snap, err
	}
	snap.RangeStart = rangeStart.UTC().Format(time.RFC3339)
	snap.RangeEnd = rangeEnd.UTC().Format(time.RFC3339)
	snap.RunHash = hash

	if err := s.Store.Pool.QueryRow(ctx, `
		SELECT COUNT(*), COALESCE(SUM(bf.energy_kwh),0), COALESCE(SUM(bf.water_l),0),
		       COALESCE(SUM(bf.gas_m3),0), COALESCE(SUM(bf.co2e_kg),0),
		       COALESCE(SUM(pb.quantity),0), COALESCE(AVG(bf.measured_share),0)
		FROM batch_footprints bf
		JOIN production_batches pb ON pb.id = bf.batch_id
		WHERE bf.run_id = $1`, runID).Scan(
		&snap.BatchCount, &snap.TotalEnergyKWh, &snap.TotalWaterL,
		&snap.TotalGasM3, &snap.TotalCO2eKG, &snap.TotalUnits, &snap.AvgMeasuredShare,
	); err != nil {
		return snap, err
	}

	_ = s.Store.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM anomaly_records WHERE run_id = $1`, runID).Scan(&snap.AnomalyCount)
	_ = s.Store.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM recommendations WHERE run_id = $1`, runID).Scan(&snap.RecommendationCount)

	// Top batches by carbon contribution.
	if rows, err := s.Store.Pool.Query(ctx, `
		SELECT pb.batch_code, p.code, bf.energy_kwh, bf.co2e_kg, bf.co2e_per_unit
		FROM batch_footprints bf
		JOIN production_batches pb ON pb.id = bf.batch_id
		JOIN products p ON p.id = pb.product_id
		WHERE bf.run_id = $1
		ORDER BY bf.co2e_kg DESC
		LIMIT 5`, runID); err == nil {
		for rows.Next() {
			var b advisor.BatchBrief
			if err := rows.Scan(&b.BatchCode, &b.ProductCode, &b.EnergyKWh, &b.CO2eKG, &b.CO2ePerUnit); err == nil {
				snap.TopBatches = append(snap.TopBatches, b)
			}
		}
		rows.Close()
	}

	// Most significant anomalies.
	if rows, err := s.Store.Pool.Query(ctx, `
		SELECT pb.batch_code, p.code, ar.metric, ar.expected, ar.actual, ar.z_score, ar.severity,
		       COALESCE(ar.explanation->>'summary', '')
		FROM anomaly_records ar
		JOIN production_batches pb ON pb.id = ar.batch_id
		JOIN products p ON p.id = pb.product_id
		WHERE ar.run_id = $1
		ORDER BY ABS(ar.z_score) DESC
		LIMIT 5`, runID); err == nil {
		for rows.Next() {
			var a advisor.AnomalyBrief
			if err := rows.Scan(&a.BatchCode, &a.ProductCode, &a.Metric, &a.Expected, &a.Actual, &a.ZScore, &a.Severity, &a.Summary); err == nil {
				snap.Anomalies = append(snap.Anomalies, a)
			}
		}
		rows.Close()
	}

	// Highest-value shift recommendations.
	if rows, err := s.Store.Pool.Query(ctx, `
		SELECT pb.batch_code, p.code, r.current_start, r.suggested_start,
		       r.saving_co2e_kg, r.saving_low, r.saving_high, COALESCE(r.note, '')
		FROM recommendations r
		JOIN production_batches pb ON pb.id = r.batch_id
		JOIN products p ON p.id = pb.product_id
		WHERE r.run_id = $1
		ORDER BY r.saving_co2e_kg DESC
		LIMIT 5`, runID); err == nil {
		for rows.Next() {
			var r advisor.RecommendationBrief
			var currentStart, suggestedStart time.Time
			if err := rows.Scan(&r.BatchCode, &r.ProductCode, &currentStart, &suggestedStart,
				&r.SavingCO2eKG, &r.SavingLow, &r.SavingHigh, &r.Note); err == nil {
				r.CurrentStart = currentStart.UTC().Format(time.RFC3339)
				r.SuggestedStart = suggestedStart.UTC().Format(time.RFC3339)
				snap.Recommendations = append(snap.Recommendations, r)
			}
		}
		rows.Close()
	}

	// Machine idle share (electricity).
	if rows, err := s.Store.Pool.Query(ctx, `
		SELECT m.code,
		       COALESCE(SUM(a.amount) FILTER (WHERE a.category = 'idle'), 0) AS idle_kwh,
		       COALESCE(SUM(a.amount), 0) AS total_kwh
		FROM allocation_slices a
		JOIN machines m ON m.id = a.machine_id
		WHERE a.run_id = $1 AND a.resource = 'electricity'
		GROUP BY m.code
		ORDER BY m.code`, runID); err == nil {
		for rows.Next() {
			var m advisor.IdleMachine
			if err := rows.Scan(&m.Machine, &m.IdleKWh, &m.TotalKWh); err == nil {
				if m.TotalKWh > 0 {
					m.IdleShare = m.IdleKWh / m.TotalKWh
				}
				snap.IdleByMachine = append(snap.IdleByMachine, m)
			}
		}
		rows.Close()
		// Highest idle share first for the local briefing.
		for i := 1; i < len(snap.IdleByMachine); i++ {
			for j := i; j > 0 && snap.IdleByMachine[j].IdleShare > snap.IdleByMachine[j-1].IdleShare; j-- {
				snap.IdleByMachine[j], snap.IdleByMachine[j-1] = snap.IdleByMachine[j-1], snap.IdleByMachine[j]
			}
		}
	}

	// Per-product intensity comparison.
	if rows, err := s.Store.Pool.Query(ctx, `
		SELECT p.code, COALESCE(p.name, ''), COUNT(*),
		       COALESCE(AVG(bf.energy_per_unit), 0),
		       COALESCE(AVG(bf.water_per_unit), 0),
		       COALESCE(AVG(bf.co2e_per_unit), 0),
		       COALESCE(SUM(bf.co2e_kg), 0)
		FROM batch_footprints bf
		JOIN production_batches pb ON pb.id = bf.batch_id
		JOIN products p ON p.id = pb.product_id
		WHERE bf.run_id = $1
		GROUP BY p.code, p.name
		ORDER BY p.code`, runID); err == nil {
		for rows.Next() {
			var p advisor.ProductBrief
			if err := rows.Scan(&p.ProductCode, &p.ProductName, &p.BatchCount,
				&p.EnergyPerUnit, &p.WaterPerUnit, &p.CO2ePerUnit, &p.TotalCO2eKG); err == nil {
				snap.Products = append(snap.Products, p)
			}
		}
		rows.Close()
	}

	return snap, nil
}
