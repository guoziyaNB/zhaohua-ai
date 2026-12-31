package bridge

import (
	"encoding/json"
	"os"
	"strings"
)

// ModelPrice represents USD cost per 1,000,000 tokens.
type ModelPrice struct {
	InputPerMillion       float64 `json:"input_per_million"`
	CachedInputPerMillion float64 `json:"cached_input_per_million"`
	OutputPerMillion      float64 `json:"output_per_million"`
	ReasoningPerMillion   float64 `json:"reasoning_per_million,omitempty"`
}

type pricingFile struct {
	Version int                   `json:"version"`
	Default ModelPrice            `json:"default"`
	Models  map[string]ModelPrice `json:"models"`
}

// PricingTable estimates request USD cost by matching exact or prefix model IDs.
type PricingTable struct {
	fallback ModelPrice
	models   map[string]ModelPrice
}

func loadPricingTable(path string) *PricingTable {
	pt := &PricingTable{
		fallback: ModelPrice{
			InputPerMillion:       2.0,
			CachedInputPerMillion: 0.5,
			OutputPerMillion:      8.0,
		},
		models: map[string]ModelPrice{
			"gpt-6":             {InputPerMillion: 2.0, CachedInputPerMillion: 0.2, OutputPerMillion: 12.0},
			"gpt-6-astra":       {InputPerMillion: 2.0, CachedInputPerMillion: 0.2, OutputPerMillion: 12.0},
			"gpt-6-sol":         {InputPerMillion: 1.5, CachedInputPerMillion: 0.15, OutputPerMillion: 10.0},
			"gpt-6.1":           {InputPerMillion: 2.0, CachedInputPerMillion: 0.2, OutputPerMillion: 12.0},
			"gpt-6.2":           {InputPerMillion: 2.0, CachedInputPerMillion: 0.2, OutputPerMillion: 12.0},
			"gpt-6.3":           {InputPerMillion: 2.0, CachedInputPerMillion: 0.2, OutputPerMillion: 12.0},
			"gpt-5.6":           {InputPerMillion: 1.25, CachedInputPerMillion: 0.125, OutputPerMillion: 10.0},
			"gpt-5.6-sol":       {InputPerMillion: 1.25, CachedInputPerMillion: 0.125, OutputPerMillion: 10.0},
			"gpt-5.6-terra":     {InputPerMillion: 1.25, CachedInputPerMillion: 0.125, OutputPerMillion: 10.0},
			"gpt-5":             {InputPerMillion: 1.25, CachedInputPerMillion: 0.125, OutputPerMillion: 10.0},
			"gpt-5-mini":        {InputPerMillion: 0.25, CachedInputPerMillion: 0.025, OutputPerMillion: 2.0},
			"gpt-5-nano":        {InputPerMillion: 0.05, CachedInputPerMillion: 0.005, OutputPerMillion: 0.4},
			"gpt-5-codex":       {InputPerMillion: 1.25, CachedInputPerMillion: 0.125, OutputPerMillion: 10.0},
			"gpt-4.1":           {InputPerMillion: 2.0, CachedInputPerMillion: 0.5, OutputPerMillion: 8.0},
			"gpt-4.1-mini":      {InputPerMillion: 0.4, CachedInputPerMillion: 0.1, OutputPerMillion: 1.6},
			"gpt-4o":            {InputPerMillion: 2.5, CachedInputPerMillion: 1.25, OutputPerMillion: 10.0},
			"o3":                {InputPerMillion: 2.0, CachedInputPerMillion: 0.5, OutputPerMillion: 8.0},
			"o4-mini":           {InputPerMillion: 1.1, CachedInputPerMillion: 0.275, OutputPerMillion: 4.4},
			"claude-opus-4":     {InputPerMillion: 15.0, CachedInputPerMillion: 1.5, OutputPerMillion: 75.0},
			"claude-sonnet-4":   {InputPerMillion: 3.0, CachedInputPerMillion: 0.3, OutputPerMillion: 15.0},
			"claude-3-7-sonnet": {InputPerMillion: 3.0, CachedInputPerMillion: 0.3, OutputPerMillion: 15.0},
			"claude-haiku-4":    {InputPerMillion: 1.0, CachedInputPerMillion: 0.1, OutputPerMillion: 5.0},
			"gemini-3":          {InputPerMillion: 2.0, CachedInputPerMillion: 0.2, OutputPerMillion: 12.0},
			"gemini-3-pro":      {InputPerMillion: 2.0, CachedInputPerMillion: 0.2, OutputPerMillion: 12.0},
			"gemini-3-flash":    {InputPerMillion: 0.5, CachedInputPerMillion: 0.05, OutputPerMillion: 3.0},
			"gemini-2.5-pro":    {InputPerMillion: 1.25, CachedInputPerMillion: 0.31, OutputPerMillion: 10.0},
			"gemini-2.5-flash":  {InputPerMillion: 0.3, CachedInputPerMillion: 0.075, OutputPerMillion: 2.5},
			"deepseek-chat":     {InputPerMillion: 0.27, CachedInputPerMillion: 0.07, OutputPerMillion: 1.1},
			"deepseek-reasoner": {InputPerMillion: 0.55, CachedInputPerMillion: 0.14, OutputPerMillion: 2.19},
			"qwen3":             {InputPerMillion: 0.4, CachedInputPerMillion: 0.1, OutputPerMillion: 1.6},
			"glm-4":             {InputPerMillion: 0.5, CachedInputPerMillion: 0.1, OutputPerMillion: 2.0},
			"kimi":              {InputPerMillion: 0.6, CachedInputPerMillion: 0.15, OutputPerMillion: 2.5},
		},
	}

	if strings.TrimSpace(path) == "" {
		return pt
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return pt
	}
	var pf pricingFile
	if err := json.Unmarshal(raw, &pf); err != nil {
		return pt
	}
	if pf.Default.InputPerMillion > 0 || pf.Default.OutputPerMillion > 0 {
		pt.fallback = pf.Default
	}
	for k, v := range pf.Models {
		pt.models[strings.ToLower(strings.TrimSpace(k))] = v
	}
	return pt
}

func (pt *PricingTable) Lookup(modelID string) ModelPrice {
	if pt == nil {
		return ModelPrice{InputPerMillion: 2.0, CachedInputPerMillion: 0.5, OutputPerMillion: 8.0}
	}
	norm := strings.ToLower(strings.TrimSpace(modelID))
	if idx := strings.LastIndex(norm, "/"); idx >= 0 && idx+1 < len(norm) {
		norm = norm[idx+1:]
	}
	if p, ok := pt.models[norm]; ok {
		return p
	}
	// Longest prefix match (e.g. "claude-sonnet-4-6-20260201" -> "claude-sonnet-4").
	bestLen := 0
	var best ModelPrice
	for k, v := range pt.models {
		if strings.HasPrefix(norm, k) && len(k) > bestLen {
			bestLen = len(k)
			best = v
		}
	}
	if bestLen > 0 {
		return best
	}
	return pt.fallback
}

func (pt *PricingTable) EstimateUSD(modelID string, inputTokens, cachedTokens, outputTokens, reasoningTokens int64) float64 {
	p := pt.Lookup(modelID)
	uncached := inputTokens - cachedTokens
	if uncached < 0 {
		uncached = 0
	}
	cachedRate := p.CachedInputPerMillion
	if cachedRate <= 0 {
		cachedRate = p.InputPerMillion * 0.25
	}
	reasoningRate := p.ReasoningPerMillion
	if reasoningRate <= 0 {
		reasoningRate = p.OutputPerMillion
	}
	// Most providers already include reasoning tokens inside outputTokens; only
	// bill reasoning separately when outputTokens == 0 and reasoningTokens > 0.
	billOut := outputTokens
	billReason := int64(0)
	if billOut == 0 && reasoningTokens > 0 {
		billReason = reasoningTokens
	}
	return (float64(uncached)*p.InputPerMillion +
		float64(cachedTokens)*cachedRate +
		float64(billOut)*p.OutputPerMillion +
		float64(billReason)*reasoningRate) / 1_000_000.0
}
