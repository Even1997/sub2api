package service

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestSIWCAgentRouting(t *testing.T) {
	const model = "gpt-6.3-astra"
	const ordinary = `{"model":"gpt-6.3-astra","input":[{"role":"user","content":"agent_message and spawn_agent"}],"tools":[{"type":"function","name":"spawn_agent"}]}`
	const continuation = `{"model":"gpt-6.3-astra","input":[{"type":"agent_message","author":"/root/worker","recipient":"/root","encrypted_content":"fixture"},{"role":"user","content":"continue"}]}`
	groupID := int64(715)
	parent, _ := deriveOpenAISessionHashes("parent")
	t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
	for _, advanced := range []string{"false", "true"} {
		for _, tc := range []struct {
			name, body, header, value string
			rebuild, cool, siwcOnly   bool
			want, afterExclusion      int64
		}{
			{name: "ordinary", body: ordinary, want: 1},
			{name: "worker", body: ordinary, header: openAISubagentHeader, value: "worker", want: 2, afterExclusion: 1},
			{name: "parent", body: ordinary, header: codexParentThreadIDHeader, value: "parent", want: 2, afterExclusion: 1},
			{name: "parent affinity", body: ordinary, header: codexTurnMetadataHeader, value: `{"subagent_kind":"collab_spawn","parent_thread_id":"parent"}`, want: 2, afterExclusion: 1},
			{name: "guardian", body: ordinary, header: openAISubagentHeader, value: "guardian", want: 2, afterExclusion: 1},
			{name: "guardian SIWC only", body: `{"model":"gpt-6.3-astra","input":"review","stream":true}`, header: openAISubagentHeader, value: "guardian", siwcOnly: true, want: 1},
			{name: "worker SIWC only", body: ordinary, header: openAISubagentHeader, value: "worker", siwcOnly: true, want: 1},
			{name: "guardian SIWC exhausted", body: ordinary, header: openAISubagentHeader, value: "guardian", siwcOnly: true, cool: true, want: 0},
			{name: "guardian SIWC opaque", body: continuation, header: openAISubagentHeader, value: "guardian", siwcOnly: true, rebuild: true, want: 0},
			{name: "review on cooldown", body: `{"input":"review","client_metadata":{"x-codex-turn-metadata":{"subagent_kind":"review"}}}`, cool: true, want: 1},
			{name: "guardian agent item", body: `{"input":[{"type":"agent_message","content":"result"}]}`, header: openAISubagentHeader, value: "guardian", want: 2},
			{name: "guardian conversation", body: `{"conversation":"conv_123","input":"review"}`, header: openAISubagentHeader, value: "guardian", rebuild: true, want: 2},
			{name: "guardian reference", body: `{"input":[{"type":"item_reference","id":"msg_1"}]}`, header: openAISubagentHeader, value: "guardian", want: 2},
			{name: "nested metadata", body: `{"type":"response.create","response":{"client_metadata":{"x-openai-subagent":"worker"}}}`, want: 2},
			{name: "agent item", body: `{"input":[{"type":"agent_message","content":"result"}]}`, want: 2},
			{name: "encrypted continuation", body: continuation, rebuild: true, want: 2},
			{name: "quota cooldown", body: continuation, rebuild: true, cool: true, want: 0},
		} {
			t.Run("advanced="+advanced+"/"+tc.name, func(t *testing.T) {
				accounts := []Account{
					{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{groupID}, Extra: map[string]any{OpenAISIWCEnabledKey: true}},
					{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{groupID}, Priority: 10},
				}
				if tc.siwcOnly {
					accounts = accounts[:1]
				}
				if tc.cool {
					reset := time.Now().Add(time.Hour)
					accounts[len(accounts)-1].RateLimitResetAt = &reset
				}
				cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{"openai:child": 1, "openai:" + parent: 1}}
				s := &OpenAIGatewayService{
					cfg: &config.Config{}, cache: cache,
					accountRepo:        schedulerGroupAwareOpenAIAccountRepo{schedulerTestOpenAIAccountRepo{accounts: accounts}},
					rateLimitService:   newOpenAIAdvancedSchedulerRateLimitService(advanced),
					settingService:     NewSettingService(&codexPolicyMigrationRepoStub{values: map[string]string{SettingKeyOpenAI409OmitEncryptedHistoryEnabled: "true"}}, nil),
					concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{acquireResults: map[int64]bool{1: true, 2: true}}),
				}
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
				c.Set("api_key", &APIKey{ID: 715, GroupID: &groupID})
				if tc.header != "" {
					c.Request.Header.Set(tc.header, tc.value)
				}
				body := []byte(tc.body)
				ctx := WithOpenAIGuardianParentAffinity(context.Background(), c, body, model)
				ctx = s.WithOpenAIAgentMessageRecovery(ctx, c, body, "child", model)
				ctx, body, changed, err := s.PrepareOpenAI409ReadableContinuation(ctx, c, body, "child", model)
				require.NoError(t, err)
				require.Equal(t, tc.rebuild, changed)
				sel, _, err := s.SelectAccountWithScheduler(ctx, &groupID, "", "child", model, nil, OpenAIUpstreamTransportAny, false)
				if tc.want == 0 {
					require.ErrorIs(t, err, ErrNoAvailableAccounts)
					require.Nil(t, sel)
					return
				}
				require.NoError(t, err)
				require.NotNil(t, sel)
				if sel.ReleaseFunc != nil {
					defer sel.ReleaseFunc()
				}
				require.Equal(t, tc.want, sel.Account.ID)
				require.NoError(t, s.checkOpenAIAgentRecoveryDispatch(ctx, c, sel.Account, body))
				require.Equal(t, int64(1), cache.sessionBindings["openai:"+parent])
				if tc.want == 2 {
					retry, _, err := s.SelectAccountWithScheduler(ctx, &groupID, "", "child", model, map[int64]struct{}{2: {}}, OpenAIUpstreamTransportAny, false)
					if tc.afterExclusion != 0 {
						require.NoError(t, err)
						require.Equal(t, tc.afterExclusion, retry.Account.ID)
						require.NoError(t, s.checkOpenAIAgentRecoveryDispatch(ctx, c, retry.Account, body))
						if retry.ReleaseFunc != nil {
							retry.ReleaseFunc()
						}
						return
					}
					require.ErrorIs(t, err, ErrNoAvailableAccounts)
				}
			})
		}
	}
}
