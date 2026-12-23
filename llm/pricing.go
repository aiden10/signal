package llm

import (
	"strings"
	"time"

	"google.golang.org/genai"
	"signal/models"
)

// ModelPricing holds USD rates per 1,000,000 tokens.
type ModelPricing struct {
	InputPerMillion       float64
	CachedInputPerMillion float64
	OutputPerMillion      float64 // applies to both candidate output and thinking tokens
}

var knownModelPricing = []struct {
	prefix  string
	pricing ModelPricing
}{
	{
		prefix: "gemini-helium",
		pricing: ModelPricing{
			InputPerMillion:       1.50,
			CachedInputPerMillion: 0.075,
			OutputPerMillion:      7.50,
		},
	},
	{
		prefix: "gemini-4-hydrogen",
		pricing: ModelPricing{
			InputPerMillion:       1.50,
			CachedInputPerMillion: 0.075,
			OutputPerMillion:      7.50,
		},
	},
	{
		prefix: "gemini-4-neon",
		pricing: ModelPricing{
			InputPerMillion:       3.00,
			CachedInputPerMillion: 0.15,
			OutputPerMillion:      15.00,
		},
	},
	{
		prefix: "gemini-4-carbon",
		pricing: ModelPricing{
			InputPerMillion:       4.00,
			CachedInputPerMillion: 0.20,
			OutputPerMillion:      20.00,
		},
	},
	{
		prefix: "gemini-3.5-flash-lite",
		pricing: ModelPricing{
			InputPerMillion:       0.30,
			CachedInputPerMillion: 0.03,
			OutputPerMillion:      2.50,
		},
	},
	{
		prefix: "gemini-2.5-flash",
		pricing: ModelPricing{
			InputPerMillion:       0.30,
			CachedInputPerMillion: 0.03,
			OutputPerMillion:      2.50,
		},
	},
}

func PricingForModel(model string) ModelPricing {
	lower := strings.ToLower(strings.TrimSpace(model))
	for _, entry := range knownModelPricing {
		if strings.HasPrefix(lower, entry.prefix) {
			return entry.pricing
		}
	}
	return knownModelPricing[0].pricing
}

func UsageFromMetadata(model string, meta *genai.GenerateContentResponseUsageMetadata) (models.APIUsage, bool) {
	if meta == nil {
		return models.APIUsage{}, false
	}

	promptTokens := int64(meta.PromptTokenCount)
	cachedTokens := int64(meta.CachedContentTokenCount)
	toolPromptTokens := int64(meta.ToolUsePromptTokenCount)
	candTokens := int64(meta.CandidatesTokenCount)
	thoughtsTokens := int64(meta.ThoughtsTokenCount)

	if promptTokens == 0 && cachedTokens == 0 && toolPromptTokens == 0 && candTokens == 0 && thoughtsTokens == 0 {
		return models.APIUsage{}, false
	}

	if cachedTokens < 0 {
		cachedTokens = 0
	}
	uncachedInput := promptTokens - cachedTokens
	if uncachedInput < 0 {
		uncachedInput = 0
	}
	uncachedInput += maxInt64(0, toolPromptTokens)

	totalInput := uncachedInput + cachedTokens
	totalOutput := maxInt64(0, candTokens) + maxInt64(0, thoughtsTokens)

	rates := PricingForModel(model)
	cost := (float64(uncachedInput)/1_000_000.0)*rates.InputPerMillion +
		(float64(cachedTokens)/1_000_000.0)*rates.CachedInputPerMillion +
		(float64(totalOutput)/1_000_000.0)*rates.OutputPerMillion

	return models.APIUsage{
		YearMonth:      time.Now().UTC().Format("2006-01"),
		Model:          model,
		InputTokens:    totalInput,
		CachedTokens:   cachedTokens,
		OutputTokens:   totalOutput,
		ThoughtsTokens: maxInt64(0, thoughtsTokens),
		CostUSD:        cost,
	}, true
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
