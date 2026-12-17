//go:build unit

package service

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestVideoReadInflightTurnPricing(t *testing.T) {
	ctx := context.Background()
	id := int64(7)
	const model = "gpt-6.3-astra"
	in, out, fast, perRequest := 1e-6, 2e-6, 3.0, 0.25
	pricing := ChannelModelPricing{Models: []string{model}, BillingMode: BillingModeToken, InputPrice: &in, OutputPrice: &out, FastMultiplier: &fast}
	group := &Group{ID: id, Platform: PlatformOpenAI, RateMultiplier: 2, ModelPricing: []ChannelModelPricing{pricing}}
	key := &APIKey{User: &User{ID: 1}, GroupID: &id, Group: group}
	svc := newInflightEstimateGateway(t, nil)
	// The gateway fixture reserves 1,000 output tokens for each turn.
	req := InflightEstimateRequest{Model: model, BodyBytes: 4000, Turns: 3, ExtraTurnBodyBytes: 2000}
	check := func(want float64) {
		t.Helper()
		got, ok := svc.EstimateInflightReservation(ctx, key, req)
		require.True(t, ok)
		require.InDelta(t, want, got, 1e-10)
	}
	// 1000 original tokens, then 500 frame tokens + the preceding outputs.
	total := float64(1000+2500+3500)*in + 3000*out
	check(total * 2)
	req.ServiceTier = "priority"
	check(total * 2 * fast)
	group.FreeOpenAIFast = true
	check(total * 2)
	group.FreeOpenAIFast = false
	group.ForceOpenAIFast = true
	req.ServiceTier = ""
	check(total * 2 * fast)
	group.ForceOpenAIFast = false
	req.ExtraTurnBodyBytes = 16 << 20
	check((float64(1000+202000+203000)*in + 3000*out) * 2)
	group.ModelPricing = []ChannelModelPricing{{Models: []string{model}, BillingMode: BillingModePerRequest, PerRequestPrice: &perRequest}}
	check(perRequest * 2)
}

func TestVideoReadTurnTierAndPartialUsageSettlement(t *testing.T) {
	for _, tc := range []struct {
		name                string
		freeFast, freeUltra bool
	}{
		{"neither_free", false, false},
		{"only_fast", true, false},
		{"only_ultrafast", false, true},
		{"both_free", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := &openAIRecordUsageLogRepoStub{inserted: true}
			users := &openAIRecordUsageUserRepoStub{}
			svc := newOpenAIRecordUsageServiceForTest(logs, users, &openAIRecordUsageSubRepoStub{}, nil)
			svc.resolver = NewModelPricingResolver(nil, svc.billingService)
			id := int64(8)
			const model = "gpt-6.2-astra"
			price, fast := 0.001, 3.0
			key := &APIKey{ID: 2, GroupID: &id, Group: &Group{ID: id, Platform: PlatformOpenAI, Hydrated: true, Status: StatusActive, RateMultiplier: 1,
				FreeOpenAIFast: tc.freeFast, FreeOpenAIUltrafast: tc.freeUltra,
				ModelPricing: []ChannelModelPricing{{Models: []string{model}, BillingMode: BillingModeToken, InputPrice: &price, FastMultiplier: &fast}}}}
			// A failed final turn still reported usage. The aggregate must not be
			// charged a second time or billed at the last (standard) tier.
			result := &OpenAIForwardResult{RequestID: "video_partial", Model: model, ObservedUsageOnError: true, Usage: OpenAIUsage{InputTokens: 300},
				TurnUsages: []OpenAIUsage{
					{InputTokens: 100, RequestedServiceTier: "priority", ObservedServiceTier: "default", HasTurnServiceTier: true},
					{InputTokens: 100, RequestedServiceTier: "ultrafast", ObservedServiceTier: "default", HasTurnServiceTier: true},
					{InputTokens: 100, HasTurnServiceTier: true},
				}}
			err := svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{Result: result, APIKey: key, User: &User{ID: 11}, Account: &Account{ID: 3, Platform: PlatformOpenAI, Type: AccountTypeOAuth}})
			require.NoError(t, err)
			require.Equal(t, 1, logs.calls)
			require.Equal(t, 1, users.deductCalls)
			require.NotNil(t, logs.lastLog)
			require.True(t, result.ObservedUsageOnError)
			require.Equal(t, 300, logs.lastLog.InputTokens)
			// Compare to the local tariff applied as three independent requests.
			var total, customer float64
			for i, turn := range result.TurnUsages {
				singleLogs := &openAIRecordUsageLogRepoStub{inserted: true}
				single := newOpenAIRecordUsageServiceForTest(singleLogs, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
				single.resolver = NewModelPricingResolver(nil, single.billingService)
				req := &OpenAIForwardResult{RequestID: fmt.Sprintf("standalone_%d", i), Model: model, Usage: OpenAIUsage{InputTokens: turn.InputTokens}, ServiceTier: &turn.RequestedServiceTier, UpstreamResponseServiceTier: turn.ObservedServiceTier}
				require.NoError(t, single.RecordUsage(context.Background(), &OpenAIRecordUsageInput{Result: req, APIKey: key, User: &User{ID: 11}, Account: &Account{ID: 3, Platform: PlatformOpenAI, Type: AccountTypeOAuth}}))
				require.NotNil(t, singleLogs.lastLog)
				total += singleLogs.lastLog.TotalCost
				customer += singleLogs.lastLog.ActualCost
			}
			require.Positive(t, total)
			require.InDelta(t, total, logs.lastLog.TotalCost, 1e-10)
			require.InDelta(t, customer, logs.lastLog.ActualCost, 1e-10)
			require.Equal(t, "priority", result.TurnUsages[0].BillingServiceTier)
			require.Equal(t, "ultrafast", result.TurnUsages[1].BillingServiceTier)
			if tc.freeFast || tc.freeUltra {
				require.NotNil(t, logs.lastLog.CustomerCostDetails)
				require.Equal(t, tc.freeFast, logs.lastLog.CustomerCostDetails.FreeFast)
				require.Equal(t, tc.freeUltra, logs.lastLog.CustomerCostDetails.FreeUltrafast)
			}
		})
	}
}

func TestVideoReadAccountStatsTurns(t *testing.T) {
	id := int64(9)
	const model = "gpt-6.3-astra"
	low, high, flat := 0.001, 0.01, 0.35
	for _, tc := range []struct {
		name    string
		pricing ChannelModelPricing
		want    float64
	}{
		{"intervals_per_turn", ChannelModelPricing{BillingMode: BillingModeToken, InputPrice: &low, Intervals: []PricingInterval{{MinTokens: 150, InputPrice: &high}}}, 0.2},
		{"flat_once", ChannelModelPricing{BillingMode: BillingModePerRequest, PerRequestPrice: &flat}, flat},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := tc.pricing
			p.Models = []string{model}
			p.Platform = PlatformOpenAI
			ch := Channel{ID: 1, Status: StatusActive, GroupIDs: []int64{id}, AccountStatsPricingRules: []AccountStatsPricingRule{{AccountIDs: []int64{1}, Pricing: []ChannelModelPricing{p}}}}
			channels := newTestChannelService(makeStandardRepo(ch, map[int64]string{id: PlatformOpenAI}))
			log := &UsageLog{}
			turns := []OpenAIUsage{{InputTokens: 100}, {InputTokens: 100}}
			applyAccountStatsCostWithTurns(context.Background(), log, channels, nil, 1, id, model, model, UsageTokens{InputTokens: 200}, turns, 7, time.Now(), nil, false)
			require.NotNil(t, log.AccountStatsCost)
			require.InDelta(t, tc.want, *log.AccountStatsCost, 1e-10)
		})
	}
}

func TestVideoReadCacheReductionMatchesIndividualTurns(t *testing.T) {
	const model = "gpt-6.2-astra"
	start := 50.0
	id := int64(8)
	price, cachePrice := 0.001, 0.0001
	group := &Group{ID: id, Platform: PlatformOpenAI, Hydrated: true, Status: StatusActive, RateMultiplier: 1,
		CacheReadReductionRules: []CacheReadReductionRule{{Model: model, Percent: 50, StartHitRatePercent: &start}},
		ModelPricing:            []ChannelModelPricing{{Models: []string{model}, BillingMode: BillingModeToken, InputPrice: &price, CacheReadPrice: &cachePrice}}}
	record := func(turns []OpenAIUsage) *UsageLog {
		logs := &openAIRecordUsageLogRepoStub{inserted: true}
		svc := newOpenAIRecordUsageServiceForTest(logs, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
		svc.resolver = NewModelPricingResolver(nil, svc.billingService)
		result := &OpenAIForwardResult{RequestID: "video_cache", Model: model}
		for _, u := range turns {
			accumulateOpenAIUsage(&result.Usage, u)
		}
		if len(turns) > 1 {
			result.TurnUsages = turns
		}
		require.NoError(t, svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{Result: result, APIKey: &APIKey{ID: 2, GroupID: &id, Group: group}, User: &User{ID: 11}, Account: &Account{ID: 3, Platform: PlatformOpenAI, Type: AccountTypeOAuth}}))
		require.NotNil(t, logs.lastLog)
		return logs.lastLog
	}
	turns := []OpenAIUsage{{InputTokens: 100, CacheReadInputTokens: 100}, {InputTokens: 100}}
	a, b := record(turns[:1]), record(turns[1:])
	both := record(turns)
	require.Equal(t, 50, both.CacheReadTokens)
	require.Equal(t, 150, both.InputTokens)
	require.InDelta(t, a.ActualCost+b.ActualCost, both.ActualCost, 1e-10)
}

// Each 300k Sol turn is below the subscription threshold. The 600k aggregate
// must not trigger the long-context surcharge on either side of the ledger.
func TestVideoReadSolIndividualThresholdAndFreeFast(t *testing.T) {
	logs := &openAIRecordUsageLogRepoStub{inserted: true}
	svc := newOpenAIRecordUsageServiceForTest(logs, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
	svc.channelService = newTestChannelServiceForStats(t, &Channel{ID: 1, Status: StatusActive}, 1, PlatformOpenAI)
	key := openAIRecordUsageAPIKeyWithGroup(svc, 1, true)
	key.GroupID = i64p(1)
	key.Group.Platform = PlatformOpenAI
	key.Group.RateMultiplier = 1
	key.Group.FreeOpenAIFast = true
	result := &OpenAIForwardResult{RequestID: "video_sol", Model: "gpt-6.1-sol", Usage: OpenAIUsage{InputTokens: 600000}, TurnUsages: []OpenAIUsage{
		{InputTokens: 300000, RequestedServiceTier: "priority", HasTurnServiceTier: true},
		{InputTokens: 300000, HasTurnServiceTier: true},
	}}
	require.NoError(t, svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
		Result: result, APIKey: key, User: &User{ID: 2}, Account: &Account{ID: 3, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Extra: map[string]any{openAILongContextBillingEnabledKey: true}},
	}))
	require.NotNil(t, logs.lastLog)
	require.False(t, logs.lastLog.LongContextBillingApplied)
	require.InDelta(t, 1.2, logs.lastLog.ActualCost, 1e-9)
	require.InDelta(t, 1.8, logs.lastLog.TotalCost, 1e-9)
	require.NotNil(t, logs.lastLog.AccountStatsCost)
	require.InDelta(t, 1.8, *logs.lastLog.AccountStatsCost, 1e-9)
}
