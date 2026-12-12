package service

import (
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestPersistentReasoningResponses(t *testing.T) {
	body := []byte(`{"model":"gpt-6.3-astra","reasoning":{"effort":"persistent","summary":"auto"},"input":"test"}`)
	out, changed, err := ApplyAPIKeyOpenAIReasoningEffortPolicy(body, "", "", nil, "")
	require.NoError(t, err)
	require.True(t, changed)
	require.JSONEq(t, `{"model":"gpt-6.3-astra","input":"test","reasoning":{"summary":"auto","experimental":{"persistent":{"deadline":"24h"}}},"tools":[{"type":"clock"}]}`, string(out))
	require.Equal(t, "persistent", *CanonicalRequestedReasoningEffort(out))
	require.Equal(t, "persistent", *extractOpenAIReasoningEffortFromBody(out))
	repeated, changed, err := ApplyOpenAIReasoningEffortPolicy(out, "persistent", nil, "")
	require.NoError(t, err)
	require.False(t, changed)
	require.Equal(t, out, repeated)
	var request map[string]any
	require.NoError(t, json.Unmarshal(out, &request))
	applyCodexOAuthTransform(request, true, false)
	require.Equal(t, "gpt-6.3-astra", request["model"])
	require.Equal(t, "persistent", *extractOpenAIReasoningEffort(request))
	require.Equal(t, []any{map[string]any{"type": "clock"}}, request["tools"])

	frame := []byte(`{"type":"response.create","response":` + string(body) + `}`)
	ws, err := applyOpenAIWSReasoningEffortPolicy(frame, nil)
	require.NoError(t, err)
	require.JSONEq(t, string(out), gjson.GetBytes(ws, "response").Raw)
	_, err = applyOpenAIWSReasoningEffortPolicy(ws, &OpenAIWSIngressHooks{MaxReasoningEffort: "max", MaxReasoningEffortOverLimit: "deny"})
	require.ErrorAs(t, err, new(*ReasoningEffortOverLimitError))
	for _, forced := range []string{"", "medium"} {
		capped, changed, err := ApplyAPIKeyOpenAIReasoningEffortPolicy(out, forced, "high", nil, "downgrade")
		require.NoError(t, err)
		require.True(t, changed)
		require.False(t, gjson.GetBytes(capped, persistentReasoningPath).Exists())
		require.Equal(t, firstNonEmpty(forced, "high"), gjson.GetBytes(capped, "reasoning.effort").String())
	}
}

func TestPersistentReasoningRejectsInvalidRequests(t *testing.T) {
	for _, body := range []string{
		`{"model":"gpt-6-astra","reasoning":{"effort":"persistent"}}`,
		`{"model":"gpt-6.3-astra","reasoning":{"experimental":{"persistent":{"deadline":"1h"}}}}`,
		`{"model":"gpt-6.3-astra","reasoning":{"effort":"high","experimental":{"persistent":{"deadline":"24h"}}}}`,
		`{"model":"gpt-6.3-astra","messages":[],"reasoning_effort":"persistent"}`,
	} {
		_, _, err := ApplyOpenAIReasoningEffortPolicy([]byte(body), "", nil, "")
		require.ErrorAs(t, err, new(*InvalidPersistentReasoningError))
	}
}

func TestGPT63AstraCatalogAndPricing(t *testing.T) {
	const model = "gpt-6.3-astra"
	require.Equal(t, model, normalizeKnownOpenAICodexModel("openai/"+model))
	require.Equal(t, model, getNormalizedCodexModel(model))
	manifest, err := BuildCodexModelsManifest([]string{model, "gpt-6-astra"})
	require.NoError(t, err)
	entry := gjson.GetBytes(manifest, `models.#(slug=="gpt-6.3-astra")`)
	require.Equal(t, int64(1050000), entry.Get("context_window").Int())
	require.True(t, entry.Get(`supported_reasoning_levels.#(effort=="persistent")`).Exists())
	require.False(t, entry.Get(`service_tiers.#(id=="ultrafast")`).Exists())
	require.False(t, gjson.GetBytes(manifest, `models.#(slug=="gpt-6-astra").supported_reasoning_levels.#(effort=="persistent")`).Exists())
	for _, pricing := range []*PricingService{nil, {pricingData: map[string]*LiteLLMModelPricing{}}} {
		svc := NewBillingService(&config.Config{}, pricing)
		cost, err := svc.CalculateCostWithServiceTier(model, UsageTokens{InputTokens: 272000, CacheReadTokens: 1000, OutputTokens: 1000}, 1, "priority")
		require.NoError(t, err)
		require.True(t, cost.LongContextBillingApplied)
		require.InDelta(t, 272000*32e-6, cost.InputCost, 1e-10)
		require.InDelta(t, 0.12, cost.OutputCost, 1e-10)
		require.InDelta(t, 0.0016, cost.CacheReadCost, 1e-10)
	}
}
