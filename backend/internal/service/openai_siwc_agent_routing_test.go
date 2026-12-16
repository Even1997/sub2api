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
			ordinary, rebuild, cool   bool
		}{
			{name: "ordinary", body: ordinary, ordinary: true},
			{name: "worker", body: ordinary, header: openAISubagentHeader, value: "worker"},
			{name: "parent", body: ordinary, header: codexParentThreadIDHeader, value: "parent"},
			{name: "parent affinity", body: ordinary, header: codexTurnMetadataHeader, value: `{"subagent_kind":"collab_spawn","parent_thread_id":"parent"}`},
			{name: "nested metadata", body: `{"type":"response.create","response":{"client_metadata":{"x-openai-subagent":"worker"}}}`},
			{name: "agent item", body: `{"input":[{"type":"agent_message","content":"result"}]}`},
			{name: "encrypted continuation", body: continuation, rebuild: true},
			{name: "quota cooldown", body: continuation, rebuild: true, cool: true},
		} {
			t.Run("advanced="+advanced+"/"+tc.name, func(t *testing.T) {
				accounts := []Account{
					{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{groupID}, Extra: map[string]any{OpenAISIWCEnabledKey: true}},
					{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{groupID}, Priority: 10},
				}
				if tc.cool {
					reset := time.Now().Add(time.Hour)
					accounts[1].RateLimitResetAt = &reset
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
				if tc.cool {
					require.ErrorIs(t, err, ErrNoAvailableAccounts)
					require.Nil(t, sel)
					return
				}
				require.NoError(t, err)
				require.NotNil(t, sel)
				if sel.ReleaseFunc != nil {
					defer sel.ReleaseFunc()
				}
				require.Equal(t, tc.ordinary, sel.Account.IsSIWCEnabled())
				require.NoError(t, s.checkOpenAIAgentRecoveryDispatch(ctx, c, sel.Account, body))
				require.Equal(t, int64(1), cache.sessionBindings["openai:"+parent])
				if !tc.ordinary {
					_, _, err = s.SelectAccountWithScheduler(ctx, &groupID, "", "child", model, map[int64]struct{}{2: {}}, OpenAIUpstreamTransportAny, false)
					require.ErrorIs(t, err, ErrNoAvailableAccounts)
				}
			})
		}
	}
}
