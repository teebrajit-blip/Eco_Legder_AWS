package advisor

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
)

// Snapshot is the compact, read-only view of the latest calculation run that is
// sent to Amazon Bedrock (or summarized locally when Bedrock is not configured).
type Snapshot struct {
	HasRun              bool                  `json:"has_run"`
	RunID               int                   `json:"run_id,omitempty"`
	MethodVersion       string                `json:"method_version,omitempty"`
	RangeStart          string                `json:"range_start,omitempty"`
	RangeEnd            string                `json:"range_end,omitempty"`
	RunHash             string                `json:"run_hash,omitempty"`
	ConservationPassed  bool                  `json:"conservation_passed,omitempty"`
	BatchCount          int                   `json:"batch_count,omitempty"`
	TotalEnergyKWh      float64               `json:"total_energy_kwh,omitempty"`
	TotalWaterL         float64               `json:"total_water_l,omitempty"`
	TotalGasM3          float64               `json:"total_gas_m3,omitempty"`
	TotalCO2eKG         float64               `json:"total_co2e_kg,omitempty"`
	TotalUnits          float64               `json:"total_units,omitempty"`
	AvgMeasuredShare    float64               `json:"avg_measured_share,omitempty"`
	AnomalyCount        int                   `json:"anomaly_count,omitempty"`
	RecommendationCount int                   `json:"recommendation_count,omitempty"`
	TopBatches          []BatchBrief          `json:"top_batches,omitempty"`
	Anomalies           []AnomalyBrief        `json:"anomalies,omitempty"`
	Recommendations     []RecommendationBrief `json:"recommendations,omitempty"`
	IdleByMachine       []IdleMachine         `json:"idle_by_machine,omitempty"`
	Products            []ProductBrief        `json:"products,omitempty"`
}

type BatchBrief struct {
	BatchCode   string  `json:"batch_code"`
	ProductCode string  `json:"product_code"`
	EnergyKWh   float64 `json:"energy_kwh"`
	CO2eKG      float64 `json:"co2e_kg"`
	CO2ePerUnit float64 `json:"co2e_per_unit"`
}

type AnomalyBrief struct {
	BatchCode   string  `json:"batch_code"`
	ProductCode string  `json:"product_code"`
	Metric      string  `json:"metric"`
	Expected    float64 `json:"expected"`
	Actual      float64 `json:"actual"`
	ZScore      float64 `json:"z_score"`
	Severity    string  `json:"severity"`
	Summary     string  `json:"summary"`
}

type RecommendationBrief struct {
	BatchCode      string  `json:"batch_code"`
	ProductCode    string  `json:"product_code"`
	CurrentStart   string  `json:"current_start"`
	SuggestedStart string  `json:"suggested_start"`
	SavingCO2eKG   float64 `json:"saving_co2e_kg"`
	SavingLow      float64 `json:"saving_low"`
	SavingHigh     float64 `json:"saving_high"`
	Note           string  `json:"note"`
}

type IdleMachine struct {
	Machine   string  `json:"machine"`
	IdleKWh   float64 `json:"idle_kwh"`
	TotalKWh  float64 `json:"total_kwh"`
	IdleShare float64 `json:"idle_share"`
}

type ProductBrief struct {
	ProductCode   string  `json:"product_code"`
	ProductName   string  `json:"product_name"`
	BatchCount    int     `json:"batch_count"`
	EnergyPerUnit float64 `json:"energy_per_unit"`
	WaterPerUnit  float64 `json:"water_per_unit"`
	CO2ePerUnit   float64 `json:"co2e_per_unit"`
	TotalCO2eKG   float64 `json:"total_co2e_kg"`
}

// Answer is the advisor response returned by the API.
type Answer struct {
	Text   string `json:"answer"`
	Source string `json:"source"` // "bedrock" or "local"
	Model  string `json:"model,omitempty"`
	Region string `json:"region,omitempty"`
	Notice string `json:"notice,omitempty"`
}

// Advisor calls Amazon Bedrock's Converse API and falls back to a deterministic
// local summary when Bedrock is not configured or the call fails.
type Advisor struct {
	client  *bedrockruntime.Client
	ModelID string
	Region  string
}

const systemPrompt = `You are EcoLedger's sustainability analyst. Answer questions about factory energy, water, gas and carbon accounting using ONLY the JSON snapshot of the latest calculation run that the user provides.
Rules:
- Never invent numbers, batches, machines or factors. If the snapshot lacks data needed to answer, say so plainly.
- Always include units when quoting values (kWh, L, m3, kgCO2e, kg/unit).
- Be concise and actionable: short markdown bullets or numbered lists.
- Recommendations are advisory estimates for operator review, not equipment control instructions.
- If has_run is false, explain that no completed calculation run exists yet and tell the user to upload batches.csv and readings.csv and select Run Calculation.`

// NewFromEnv configures the advisor from environment variables. Bedrock is enabled
// only when BEDROCK_MODEL_ID is set; otherwise Ask returns a local briefing.
// BEDROCK_REGION overrides AWS_REGION for the Bedrock client.
func NewFromEnv(ctx context.Context) *Advisor {
	modelID := strings.TrimSpace(os.Getenv("BEDROCK_MODEL_ID"))
	if modelID == "" {
		return &Advisor{}
	}
	region := strings.TrimSpace(os.Getenv("BEDROCK_REGION"))
	opts := []func(*awsconfig.LoadOptions) error{}
	if region != "" {
		opts = append(opts, awsconfig.WithRegion(region))
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		log.Printf("advisor: failed to load AWS config: %v", err)
		return &Advisor{ModelID: modelID, Region: region}
	}
	return &Advisor{
		client:  bedrockruntime.NewFromConfig(cfg),
		ModelID: modelID,
		Region:  cfg.Region,
	}
}

// Enabled reports whether Amazon Bedrock will be used for requests.
func (a *Advisor) Enabled() bool {
	return a != nil && a.client != nil && a.ModelID != ""
}

// Ask answers a natural-language question using the latest run snapshot.
// It never fails the request: if Bedrock is unavailable it returns a local summary.
func (a *Advisor) Ask(ctx context.Context, question string, snapshot Snapshot) Answer {
	question = strings.TrimSpace(question)
	if question == "" {
		question = "Give me an executive sustainability briefing for the latest calculation run, highlighting anomalies, idle energy, and the most valuable shift recommendations."
	}
	if !a.Enabled() {
		return Answer{
			Text:   LocalBriefing(snapshot, question),
			Source: "local",
			Notice: "Amazon Bedrock is not configured. Showing a deterministic summary built from the latest run.",
		}
	}
	text, err := a.askBedrock(ctx, question, snapshot)
	if err != nil {
		log.Printf("advisor: Bedrock call failed: %v", err)
		return Answer{
			Text:   LocalBriefing(snapshot, question),
			Source: "local",
			Model:  a.ModelID,
			Region: a.Region,
			Notice: "Amazon Bedrock is unavailable, so a deterministic local summary is shown instead.",
		}
	}
	return Answer{
		Text:   text,
		Source: "bedrock",
		Model:  a.ModelID,
		Region: a.Region,
	}
}

func (a *Advisor) askBedrock(ctx context.Context, question string, snapshot Snapshot) (string, error) {
	contextJSON, err := json.Marshal(snapshot)
	if err != nil {
		return "", fmt.Errorf("marshal snapshot: %w", err)
	}
	userPrompt := fmt.Sprintf("Latest calculation run snapshot (JSON):\n%s\n\nQuestion: %s", contextJSON, question)
	out, err := a.client.Converse(ctx, &bedrockruntime.ConverseInput{
		ModelId: aws.String(a.ModelID),
		System: []types.SystemContentBlock{
			&types.SystemContentBlockMemberText{Value: systemPrompt},
		},
		Messages: []types.Message{
			{
				Role: types.ConversationRoleUser,
				Content: []types.ContentBlock{
					&types.ContentBlockMemberText{Value: userPrompt},
				},
			},
		},
		InferenceConfig: &types.InferenceConfiguration{
			MaxTokens:   aws.Int32(800),
			Temperature: aws.Float32(0.2),
		},
	})
	if err != nil {
		return "", err
	}
	msg, ok := out.Output.(*types.ConverseOutputMemberMessage)
	if !ok {
		return "", fmt.Errorf("unexpected Bedrock output type %T", out.Output)
	}
	var b strings.Builder
	for _, block := range msg.Value.Content {
		if t, ok := block.(*types.ContentBlockMemberText); ok {
			b.WriteString(t.Value)
		}
	}
	text := strings.TrimSpace(b.String())
	if text == "" {
		return "", fmt.Errorf("Bedrock returned an empty answer")
	}
	return text, nil
}

// LocalBriefing produces a deterministic, data-grounded summary of the snapshot
// without any external calls. It is used for local development and as a fallback.
func LocalBriefing(s Snapshot, question string) string {
	if !s.HasRun {
		return "**No completed calculation run found yet.**\n\n1. Open **Upload & Quality** and upload `batches.csv` and `readings.csv`.\n2. Select **Run Calculation**.\n3. Ask again for a carbon, anomaly, and scheduling briefing."
	}
	var b strings.Builder
	fmt.Fprintf(&b, "**Latest calculation run #%d**", s.RunID)
	if s.MethodVersion != "" {
		fmt.Fprintf(&b, " · method `%s`", s.MethodVersion)
	}
	if s.RangeStart != "" && s.RangeEnd != "" {
		fmt.Fprintf(&b, " · %s → %s", s.RangeStart, s.RangeEnd)
	}
	b.WriteString("\n\n")
	fmt.Fprintf(&b, "- Electricity: **%.1f kWh**\n", s.TotalEnergyKWh)
	fmt.Fprintf(&b, "- Water: **%.1f L**\n", s.TotalWaterL)
	fmt.Fprintf(&b, "- Gas: **%.2f m³**\n", s.TotalGasM3)
	fmt.Fprintf(&b, "- Carbon: **%.1f kgCO₂e** across **%d batches** (avg measured share %.0f%%)\n", s.TotalCO2eKG, s.BatchCount, s.AvgMeasuredShare*100)
	if s.TotalUnits > 0 {
		fmt.Fprintf(&b, "- Intensity: **%.3f kgCO₂e/unit**\n", s.TotalCO2eKG/s.TotalUnits)
	}
	if s.RunHash != "" {
		hash := s.RunHash
		if len(hash) > 12 {
			hash = hash[:12]
		}
		fmt.Fprintf(&b, "- Run digest: `%s…` (conservation %s)\n", hash, passLabel(s.ConservationPassed))
	}

	if s.AnomalyCount > 0 {
		fmt.Fprintf(&b, "\n**Anomalies (%d total)**\n", s.AnomalyCount)
		for i, a := range s.Anomalies {
			if i >= 3 {
				break
			}
			fmt.Fprintf(&b, "- `%s` (%s) %s: expected %.1f vs actual %.1f (z=%.2f, %s)", a.BatchCode, a.ProductCode, a.Metric, a.Expected, a.Actual, a.ZScore, a.Severity)
			if a.Summary != "" {
				fmt.Fprintf(&b, " — %s", a.Summary)
			}
			b.WriteString("\n")
		}
	}

	if len(s.Recommendations) > 0 {
		var totalSaving float64
		for _, r := range s.Recommendations {
			totalSaving += r.SavingCO2eKG
		}
		fmt.Fprintf(&b, "\n**Shift opportunities (%d total, top %d shown)**\n", s.RecommendationCount, len(s.Recommendations))
		for _, r := range s.Recommendations {
			fmt.Fprintf(&b, "- `%s` (%s): move start to %s to save ≈ **%.1f kgCO₂e** (range %.1f–%.1f kgCO₂e)\n", r.BatchCode, r.ProductCode, r.SuggestedStart, r.SavingCO2eKG, r.SavingLow, r.SavingHigh)
		}
		fmt.Fprintf(&b, "- Top-listed savings sum to ≈ **%.1f kgCO₂e**; these are advisory estimates for operator review.\n", totalSaving)
	}

	if len(s.IdleByMachine) > 0 {
		top := s.IdleByMachine[0]
		b.WriteString("\n**Idle electricity**\n")
		for _, m := range s.IdleByMachine {
			fmt.Fprintf(&b, "- %s: %.1f of %.1f kWh idle (%.1f%%)\n", m.Machine, m.IdleKWh, m.TotalKWh, m.IdleShare*100)
		}
		if top.IdleShare > 0.2 {
			fmt.Fprintf(&b, "- Highest idle share: **%s** at %.1f%%; investigate standby loads outside batch windows.\n", top.Machine, top.IdleShare*100)
		}
	}

	if len(s.Products) > 0 {
		worst := s.Products[0]
		for _, p := range s.Products[1:] {
			if p.CO2ePerUnit > worst.CO2ePerUnit {
				worst = p
			}
		}
		fmt.Fprintf(&b, "\n**Product intensity**\n- Highest carbon intensity: **%s** (%s) at %.3f kgCO₂e/unit and %.1f kWh/unit.\n", worst.ProductCode, worst.ProductName, worst.CO2ePerUnit, worst.EnergyPerUnit)
	}

	if q := strings.TrimSpace(question); q != "" && q != defaultQuestion {
		fmt.Fprintf(&b, "\n_Question received: %q — this local summary is generated from the latest run data.\n", q)
	}
	return strings.TrimSpace(b.String())
}

const defaultQuestion = "Give me an executive sustainability briefing for the latest calculation run, highlighting anomalies, idle energy, and the most valuable shift recommendations."

func passLabel(ok bool) string {
	if ok {
		return "passed"
	}
	return "failed"
}
