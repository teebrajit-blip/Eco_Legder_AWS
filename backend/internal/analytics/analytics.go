package analytics

import (
	"fmt"
	"math"
	"sort"

	"gonum.org/v1/gonum/mat"
	"gonum.org/v1/gonum/stat"
)

const MinBatchesPerProduct = 15

type BatchSample struct {
	BatchID         int
	BatchCode       string
	ProductID       int
	ProductCode     string
	Quantity        float64
	RuntimeHours    float64
	EnergyKWh       float64
	WaterL          float64
	AvgPowerKW      float64
	IdleShareAround float64
	StartHourMult   float64
}

type DeviationFactor struct {
	Factor        string  `json:"factor"`
	BatchValue    float64 `json:"batch_value"`
	BaselineValue float64 `json:"baseline_value"`
	PercentDiff   float64 `json:"percent_diff"`
}

type Explanation struct {
	Summary    string            `json:"summary"`
	TopFactors []DeviationFactor `json:"top_factors"`
}

type Anomaly struct {
	BatchID     int
	Metric      string // "energy" | "water"
	Expected    float64
	Actual      float64
	ZScore      float64
	Severity    string // "medium" | "high"
	Explanation Explanation
}

type RegressionNote struct {
	ProductCode string `json:"product_code"`
	BatchCount  int    `json:"batch_count"`
	Note        string `json:"note"`
}

type BatchPrediction struct {
	BatchID        int     `json:"batch_id"`
	BatchCode      string  `json:"batch_code"`
	ProductCode    string  `json:"product_code"`
	ExpectedEnergy float64 `json:"expected_energy"`
	ActualEnergy   float64 `json:"actual_energy"`
	IsAnomaly      bool    `json:"is_anomaly"`
}

type AnalysisResult struct {
	Anomalies   []Anomaly
	Notes       []RegressionNote
	Predictions []BatchPrediction
}

// Analyze runs per-product two-pass OLS regression using gonum, detects anomalies
// using residual z-score + IQR cross-check, and generates plain-language explanations.
func Analyze(samples []BatchSample) AnalysisResult {
	var res AnalysisResult

	byProduct := map[string][]BatchSample{}
	for _, s := range samples {
		byProduct[s.ProductCode] = append(byProduct[s.ProductCode], s)
	}

	// Deterministic product order
	var prodCodes []string
	for k := range byProduct {
		prodCodes = append(prodCodes, k)
	}
	sort.Strings(prodCodes)

	for _, pCode := range prodCodes {
		group := byProduct[pCode]
		if len(group) < MinBatchesPerProduct {
			res.Notes = append(res.Notes, RegressionNote{
				ProductCode: pCode,
				BatchCount:  len(group),
				Note:        fmt.Sprintf("Skipped regression for %s: %d batches (minimum %d required)", pCode, len(group), MinBatchesPerProduct),
			})
			continue
		}

		// Compute product medians for explanation comparisons
		medRuntimePerUnit := medianOf(group, func(b BatchSample) float64 {
			if b.Quantity <= 0 {
				return 0
			}
			return b.RuntimeHours / b.Quantity
		})
		medAvgPower := medianOf(group, func(b BatchSample) float64 { return b.AvgPowerKW })
		medIdleShare := medianOf(group, func(b BatchSample) float64 { return b.IdleShareAround })
		medStartMult := medianOf(group, func(b BatchSample) float64 { return b.StartHourMult })

		// Energy anomaly detection
		eAnoms, ePreds := detectMetric(group, "energy",
			func(b BatchSample) float64 { return b.EnergyKWh },
			medRuntimePerUnit, medAvgPower, medIdleShare, medStartMult,
		)
		res.Anomalies = append(res.Anomalies, eAnoms...)
		res.Predictions = append(res.Predictions, ePreds...)

		// Water anomaly detection
		wAnoms, _ := detectMetric(group, "water",
			func(b BatchSample) float64 { return b.WaterL },
			medRuntimePerUnit, medAvgPower, medIdleShare, medStartMult,
		)
		res.Anomalies = append(res.Anomalies, wAnoms...)
	}

	return res
}

func detectMetric(
	group []BatchSample,
	metric string,
	actualFn func(BatchSample) float64,
	medRuntimePerUnit, medAvgPower, medIdleShare, medStartMult float64,
) ([]Anomaly, []BatchPrediction) {
	n := len(group)
	if n < MinBatchesPerProduct {
		return nil, nil
	}

	// Pass 1: fit OLS on all points
	coeffs, ok := fitOLS(group, actualFn)
	if !ok {
		return nil, nil
	}

	residuals1 := make([]float64, n)
	for i, b := range group {
		exp := predict(coeffs, b)
		residuals1[i] = actualFn(b) - exp
	}
	mean1, std1 := stat.MeanStdDev(residuals1, nil)

	// Pass 2: remove points with |z| > 3 and refit so outliers don't distort baseline
	var clean []BatchSample
	if std1 > 1e-9 {
		for i, b := range group {
			z := math.Abs((residuals1[i] - mean1) / std1)
			if z <= 3.0 {
				clean = append(clean, b)
			}
		}
	}
	if len(clean) >= MinBatchesPerProduct/2 {
		if c2, ok2 := fitOLS(clean, actualFn); ok2 {
			coeffs = c2
		}
	}

	// Compute residuals on all points using robust baseline
	residuals := make([]float64, n)
	expected := make([]float64, n)
	for i, b := range group {
		expected[i] = predict(coeffs, b)
		residuals[i] = actualFn(b) - expected[i]
	}

	// Use clean residuals' mean/std if available, else all
	var refRes []float64
	if len(clean) >= 5 {
		for _, b := range clean {
			refRes = append(refRes, actualFn(b)-predict(coeffs, b))
		}
	} else {
		refRes = residuals
	}
	meanR, stdR := stat.MeanStdDev(refRes, nil)
	if stdR < 1e-9 {
		return nil, nil
	}

	sortedRes := make([]float64, len(residuals))
	copy(sortedRes, residuals)
	sort.Float64s(sortedRes)
	q1 := stat.Quantile(0.25, stat.Empirical, sortedRes, nil)
	q3 := stat.Quantile(0.75, stat.Empirical, sortedRes, nil)
	iqr := q3 - q1
	iqrHigh := q3 + 1.5*iqr
	iqrLow := q1 - 1.5*iqr

	var out []Anomaly
	anomMap := map[int]bool{}
	for i, b := range group {
		z := (residuals[i] - meanR) / stdR
		absZ := math.Abs(z)
		beyondIQR := residuals[i] > iqrHigh || residuals[i] < iqrLow

		var severity string
		if absZ >= 3.0 && beyondIQR {
			severity = "high"
		} else if absZ >= 2.5 && beyondIQR {
			severity = "medium"
		} else {
			continue
		}

		anomMap[b.BatchID] = true
		expl := buildExplanation(b, medRuntimePerUnit, medAvgPower, medIdleShare, medStartMult)
		out = append(out, Anomaly{
			BatchID:     b.BatchID,
			Metric:      metric,
			Expected:    expected[i],
			Actual:      actualFn(b),
			ZScore:      z,
			Severity:    severity,
			Explanation: expl,
		})
	}
	var preds []BatchPrediction
	if metric == "energy" {
		for i, b := range group {
			preds = append(preds, BatchPrediction{
				BatchID:        b.BatchID,
				BatchCode:      b.BatchCode,
				ProductCode:    b.ProductCode,
				ExpectedEnergy: math.Round(expected[i]*100) / 100,
				ActualEnergy:   math.Round(actualFn(b)*100) / 100,
				IsAnomaly:      anomMap[b.BatchID],
			})
		}
	}
	return out, preds
}

// fitOLS fits actual = a * quantity + b * runtime_hours + c using gonum QR.
func fitOLS(samples []BatchSample, actualFn func(BatchSample) float64) ([3]float64, bool) {
	n := len(samples)
	if n < 3 {
		return [3]float64{}, false
	}
	X := mat.NewDense(n, 3, nil)
	y := mat.NewVecDense(n, nil)
	for i, s := range samples {
		X.Set(i, 0, s.Quantity)
		X.Set(i, 1, s.RuntimeHours)
		X.Set(i, 2, 1.0)
		y.SetVec(i, actualFn(s))
	}
	var qr mat.QR
	qr.Factorize(X)
	var beta mat.VecDense
	if err := qr.SolveVecTo(&beta, false, y); err != nil {
		return [3]float64{}, false
	}
	return [3]float64{beta.AtVec(0), beta.AtVec(1), beta.AtVec(2)}, true
}

func predict(c [3]float64, b BatchSample) float64 {
	return c[0]*b.Quantity + c[1]*b.RuntimeHours + c[2]
}

func buildExplanation(b BatchSample, medRuntimePerUnit, medAvgPower, medIdleShare, medStartMult float64) Explanation {
	rpu := 0.0
	if b.Quantity > 0 {
		rpu = b.RuntimeHours / b.Quantity
	}

	candidates := []DeviationFactor{
		makeDev("Runtime per unit", rpu, medRuntimePerUnit),
		makeDev("Average power (kW)", b.AvgPowerKW, medAvgPower),
		makeDev("Idle share around batch", b.IdleShareAround, medIdleShare),
		makeDev("Start hour carbon multiplier", b.StartHourMult, medStartMult),
	}

	sort.Slice(candidates, func(i, j int) bool {
		return math.Abs(candidates[i].PercentDiff) > math.Abs(candidates[j].PercentDiff)
	})

	top := candidates
	if len(top) > 2 {
		top = top[:2]
	}

	summary := ""
	if len(top) >= 2 {
		summary = fmt.Sprintf("%s was %s baseline; %s was %s baseline.",
			top[0].Factor, formatPct(top[0].PercentDiff),
			top[1].Factor, formatPct(top[1].PercentDiff))
	} else if len(top) == 1 {
		summary = fmt.Sprintf("%s was %s baseline.", top[0].Factor, formatPct(top[0].PercentDiff))
	}

	return Explanation{
		Summary:    summary,
		TopFactors: top,
	}
}

func makeDev(name string, actual, baseline float64) DeviationFactor {
	pct := 0.0
	if math.Abs(baseline) > 1e-9 {
		pct = ((actual - baseline) / baseline) * 100.0
	}
	return DeviationFactor{
		Factor:        name,
		BatchValue:    math.Round(actual*10000) / 10000,
		BaselineValue: math.Round(baseline*10000) / 10000,
		PercentDiff:   math.Round(pct*10) / 10,
	}
}

func formatPct(pct float64) string {
	if pct >= 0 {
		return fmt.Sprintf("%.0f%% above", pct)
	}
	return fmt.Sprintf("%.0f%% below", math.Abs(pct))
}

func medianOf(group []BatchSample, fn func(BatchSample) float64) float64 {
	vals := make([]float64, len(group))
	for i, b := range group {
		vals[i] = fn(b)
	}
	sort.Float64s(vals)
	return stat.Quantile(0.5, stat.Empirical, vals, nil)
}
