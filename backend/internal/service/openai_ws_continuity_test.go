package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func continuityAccount() *Account {
	return &Account{ID: 1, Concurrency: 1, Type: AccountTypeOAuth, Platform: PlatformOpenAI, Credentials: map[string]any{"plan_type": "plus", "access_token": "fixture"}, Extra: map[string]any{"openai_oauth_responses_websockets_v2_mode": "ctx_pool", "openai_oauth_responses_websockets_v2_enabled": true}}
}

func continuityService() (*OpenAIGatewayService, *panelRateLimitSettingRepo) {
	cfg := &config.Config{}
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.OAuthEnabled = true
	cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
	cfg.Gateway.OpenAIWS.ClientHistoryRecoveryEnabled = true
	repo := &panelRateLimitSettingRepo{values: map[string]string{
		SettingKeyOpenAI409OmitEncryptedHistoryEnabled: "true",
		SettingKeyOpenAIWSContinuity:                   `{"turn_recovery":true,"history_recovery":true}`,
	}}
	return &OpenAIGatewayService{cfg: cfg, accountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{*continuityAccount()}}, settingService: NewSettingService(repo, cfg)}, repo
}

func continuityRequest() *openAIAgentRecoveryRequest {
	return &openAIAgentRecoveryRequest{userID: 11, keyID: 22, groupID: 33, model: "gpt-6.3-astra", session: "session"}
}

func TestOpenAIWSContinuityPolicy(t *testing.T) {
	s, repo := continuityService()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	c.Request.Header.Set("User-Agent", "codex_cli_rs/0.120.0")
	c.Request.Header.Set("Session_id", "s")
	r := continuityRequest()
	ctx := context.WithValue(t.Context(), openAIAgentRecoveryContextKey{}, r)
	connect := func() context.Context { return s.WithOpenAIWSContinuity(ctx, c, nil) }
	enabled := connect()
	p := wsContinuity(enabled)
	require.True(t, p.turn && p.history)
	require.True(t, s.continuityStillAllowed(enabled, r, false))
	for _, ids := range [][2]int64{{34, 23}, {0, 24}, {33, 25}} {
		other := *r
		other.groupID, other.keyID = ids[0], ids[1]
		next := s.WithOpenAIWSContinuity(context.WithValue(ctx, openAIAgentRecoveryContextKey{}, &other), c, nil)
		require.True(t, s.continuityStillAllowed(next, &other, false))
		require.True(t, s.continuityStillAllowed(next, &other, true))
		require.False(t, s.continuityStillAllowed(enabled, &other, true))
	}
	original := s.accountRepo
	for _, flag := range []string{"openai_excel_bps", OpenAISIWCEnabledKey} {
		exclusive := continuityAccount()
		exclusive.ID++
		exclusive.Extra[flag] = true
		s.accountRepo = schedulerTestOpenAIAccountRepo{accounts: []Account{*continuityAccount(), *exclusive}}
		require.Nil(t, wsContinuity(connect()).initial, "specialized accounts must keep original pre-selection handling")
		require.False(t, s.continuityStillAllowed(enabled, r, false), "a mixed pool must stop a pending turn recovery")
		require.False(t, s.continuityStillAllowed(enabled, r, true), "a mixed pool must stop a pending history recovery")
	}
	s.accountRepo = nil
	require.Nil(t, wsContinuity(connect()).initial)
	s.accountRepo = original
	for _, change := range []func(*openAIAgentRecoveryRequest){
		func(a *openAIAgentRecoveryRequest) { a.keyID++ },
		func(a *openAIAgentRecoveryRequest) { a.userID++ },
		func(a *openAIAgentRecoveryRequest) { a.groupID++ },
		func(a *openAIAgentRecoveryRequest) { a.session += "other" },
		func(a *openAIAgentRecoveryRequest) { a.model += "other" },
	} {
		other := *r
		change(&other)
		require.False(t, s.continuityStillAllowed(enabled, &other, false))
		require.NotEqual(t, r.toolKey("same_call"), other.toolKey("same_call"))
	}
	require.NoError(t, s.settingService.SetOpenAIWSContinuity(ctx, OpenAIWSContinuitySettings{HistoryRecovery: true}))
	require.False(t, s.continuityStillAllowed(enabled, r, false), "live emergency stop")
	require.True(t, s.continuityStillAllowed(enabled, r, true))
	after := connect()
	require.False(t, wsContinuity(after).turn)
	require.NoError(t, s.settingService.SetOpenAIWSContinuity(ctx, OpenAIWSContinuitySettings{TurnRecovery: true}))
	require.False(t, s.continuityStillAllowed(after, r, false), "never opt old sockets in")
	require.True(t, wsContinuity(connect()).turn)
	c.Request.Header.Del("Session_id")
	require.False(t, wsContinuity(connect()).turn)
	require.False(t, wsContinuity(s.WithOpenAIWSContinuity(ctx, c, []byte(`{"prompt_cache_key":"affinity-only"}`))).turn)
	c.Request.Header.Set("Session_id", "s")
	c.Request.Header.Set("User-Agent", "generic-sdk")
	require.False(t, wsContinuity(connect()).turn)
	c.Request.Header.Set("User-Agent", "codex_cli_rs/0.120.0")
	s.cfg.Runtime.WSNodeOwner.Enabled = true
	require.False(t, wsContinuity(connect()).turn)
	s.cfg.Runtime.WSNodeOwner.Enabled = false
	repo.mu.Lock()
	repo.getValueErr = errors.New("temporary read failure")
	repo.mu.Unlock()
	require.False(t, s.continuityStillAllowed(enabled, r, false))
	s.settingService.wsContinuity.expires = time.Time{}
	require.False(t, wsContinuity(connect()).turn)
	require.NoError(t, s.settingService.SetOpenAIWSContinuity(ctx, OpenAIWSContinuitySettings{}))
}

func TestOpenAIWSContinuityPolicyCache(t *testing.T) {
	s, repo := continuityService()
	var group sync.WaitGroup
	for range 32 {
		group.Go(func() {
			if !s.settingService.openAIWSContinuityPolicy(t.Context()).TurnRecovery {
				t.Error("global switch not loaded")
			}
		})
	}
	group.Wait()
	require.Equal(t, 1, repo.getValueCalls)
	for _, raw := range []string{"", "invalid", "null", `{"turn_recovery":"yes"}`, `{"history_recovery":true,"http_recovery":1}`} {
		s, repo := continuityService()
		repo.values[SettingKeyOpenAIWSContinuity] = raw
		require.Zero(t, s.settingService.openAIWSContinuityPolicy(t.Context()))
	}
}

func TestOpenAIWSContinuityRoutes(t *testing.T) {
	s, _ := continuityService()
	const model = "gpt-6.3-astra"
	require.True(t, s.continuityRoute(continuityAccount(), model))
	for name, mutate := range map[string]func(*Account){
		"key":        func(a *Account) { a.Type = AccountTypeAPIKey },
		"setup":      func(a *Account) { a.Type = AccountTypeSetupToken },
		"managed":    func(a *Account) { a.Extra["openai_connections_managed"] = true },
		"connection": func(a *Account) { a.AuthConnectionID = "managed" },
		"prism":      func(a *Account) { a.Extra["openai_prism_browser"] = true },
		"siwc":       func(a *Account) { a.Extra[OpenAISIWCEnabledKey] = true },
		"excel":      func(a *Account) { a.Extra["openai_excel_bps"] = true },
		"excel_mapped": func(a *Account) {
			a.Extra["openai_excel_bps"] = true
			a.Credentials["model_mapping"] = map[string]any{model: "gpt-5.6-sol"}
		},
		"shadow":         func(a *Account) { parent := int64(10); a.ParentAccountID = &parent },
		"passthrough":    func(a *Account) { a.Extra["openai_oauth_responses_websockets_v2_mode"] = "passthrough" },
		"http_bridge":    func(a *Account) { a.Extra["openai_oauth_responses_websockets_v2_mode"] = "http_bridge" },
		"off":            func(a *Account) { a.Extra["openai_oauth_responses_websockets_v2_mode"] = "off" },
		"other_platform": func(a *Account) { a.Platform = PlatformGrok },
	} {
		t.Run(name, func(t *testing.T) { a := continuityAccount(); mutate(a); require.False(t, s.continuityRoute(a, model)) })
	}
}

const continuityProofBody = `{"store":false,"input":[{"type":"agent_message","encrypted_content":"sensitive"},{"type":"function_call","name":"f","arguments":"{}","call_id":"c1"},{"type":"function_call_output","call_id":"c1","output":"reported"},{"type":"function_call","name":"f","arguments":"{}","call_id":"c2"},{"type":"function_call_output","call_id":"c2","output":"reported again"},{"type":"message","role":"user","content":"Summarize the two results"}]}`

func TestOpenAIOwnerCooldownHistorySendFence(t *testing.T) {
	s, _ := continuityService()
	r := continuityRequest()
	key := r.toolKey("c1")
	r.dispatch = &openAIAgentDispatch{enforce: true}
	r.omittedHistory = true
	r.omittedSource = &openAIAgentRecoveryRequest{dispatch: &openAIAgentDispatch{enforce: true, encrypted: true}, toolProofStatus: openAIToolProofMissing}
	r.toolProofs = map[string]openAIToolProofSnapshot{key: {raw: "failed", unverified: true}}
	for _, raw := range []string{"failed", "", "conflict", "pending:late", "replacement"} {
		s.agentMessageRecovery.toolProofs = map[string]openAIToolLocalRecord{key: {raw: raw, until: time.Now().Add(time.Minute)}}
		err := s.recheckOpenAIToolProofs(t.Context(), r)
		if raw == "failed" {
			require.NoError(t, err)
		} else {
			require.Error(t, err, "any change revokes the prior projection")
		}
	}
	r.omittedSource = nil
	r.historyRepair = &openAIWSHistoryRepair{}
	s.agentMessageRecovery.toolProofs[key] = openAIToolLocalRecord{raw: "failed", until: time.Now().Add(time.Minute)}
	require.Error(t, s.recheckOpenAIToolProofs(t.Context(), r), "WS cannot accept a failed proof")
}

func TestOpenAIWSContinuityProofFences(t *testing.T) {
	for _, tc := range []struct{ name, record, want string }{
		{"missing", "", "missing"}, {"conflict", "conflict", "delivery_conflict"}, {"failed", "failed", "delivery_conflict"},
		{"local", "local:other", "socket_only"}, {"malformed", "not-json", "invalid_record"}, {"fingerprint", `{"Call":"another fingerprint"}`, "fingerprint_mismatch"}, {"pending", "pending:fixture", "pending_timeout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := continuityService()
			r := continuityRequest()
			ctx := context.WithValue(t.Context(), openAIWSContinuityKey{}, openAIWSContinuity{initial: r, history: true})
			if tc.name == "pending" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 30*time.Millisecond)
				defer cancel()
			}
			key := r.toolKey("c2")
			s.agentMessageRecovery.toolProofs = map[string]openAIToolLocalRecord{key: {raw: tc.record, until: time.Now().Add(time.Minute)}}
			err := s.verifyOpenAIToolInputs(ctx, r, []byte(continuityProofBody))
			require.Error(t, err)
			require.Equal(t, tc.want, r.diagnostics.proofFailure)
			require.Equal(t, tc.name == "missing", r.toolProofStatus == openAIToolProofMissing)
			if tc.name == "missing" {
				require.Len(t, r.toolProofs, 2)
				require.Error(t, s.recheckOpenAIToolProofs(ctx, r), "missing proof has no executable authority")
				r.historyRepair = &openAIWSHistoryRepair{}
				require.NoError(t, s.recheckOpenAIToolProofs(ctx, r))
				s.agentMessageRecovery.toolProofs[key] = openAIToolLocalRecord{raw: "pending:late", until: time.Now().Add(time.Minute)}
				require.Error(t, s.recheckOpenAIToolProofs(ctx, r), "late writer must revoke recovery")
				require.False(t, r.completedOwnerUnchanged([32]byte{}, openAIAgentRecoveryBinding{}, true))
			}
		})
	}
}

func TestOpenAIWSContinuityReportedHistory(t *testing.T) {
	body := continuityProofBody
	for _, raw := range []string{
		strings.Replace(body, `"store":false`, `"store":true`, 1),
		strings.Replace(body, `"store":false`, `"store":false,"store":false`, 1),
		strings.Replace(body, `"store":false`, `"store":false,"conversation":"foreign"`, 1),
		strings.Replace(body, `"store":false`, `"store":false,"previous_response_id":"resp_foreign"`, 1),
		strings.Replace(body, `"output":"reported"`, `"output":[{"type":"input_image","image_url":"data:image/jpeg"}]`, 1),
		strings.Replace(body, `"output":"reported"`, `"output":null`, 1),
		strings.Replace(body, `"encrypted_content":"sensitive"`, `"encrypted_content":"sensitive","status":"in_progress"`, 1),
		strings.Replace(body, "Summarize the two results", "继续", 1),
		strings.Replace(body, `{"type":"message"`, `{"type":"web_search_call","status":"in_progress"},{"type":"message"`, 1),
		strings.Replace(body, `{"type":"message"`, `{"type":"unknown_history"},{"type":"message"`, 1),
	} {
		_, failure := openAIWSReportedItems([]byte(raw))
		require.NotEmpty(t, failure, raw)
	}
	items, why := openAIWSReportedItems([]byte(body))
	require.Empty(t, why)
	data, err := json.Marshal(items)
	require.NoError(t, err)
	require.NotContains(t, string(data), "sensitive")
	require.Equal(t, "assistant", gjson.GetBytes(data, "0.role").Str)
}

func TestOpenAIWSContinuityHistoryPrefix(t *testing.T) {
	const user = `{"role":"user","content":"first"}`
	const answer = `{"type":"message","role":"assistant","content":"answer"}`
	const delta = `{"role":"user","content":"new question"}`
	const tool = `{"type":"function_call","role":"assistant","name":"f","call_id":"c1","arguments":"{}"}`
	for _, tc := range []struct {
		name, history, sent string
		ok                  bool
	}{
		{"assistant_gap", answer, user + "," + delta, true},
		{"same", answer, user + "," + answer + "," + delta, true},
		{"lost_user", answer, answer + "," + delta, false},
		{"lost_tool", tool, user + "," + delta, false},
		{"altered_assistant", answer, user + "," + strings.Replace(answer, "answer", "other", 1) + "," + delta, false},
		{"altered_delta", answer, user + "," + strings.Replace(delta, "question", "result", 1), false},
		{"inserted", answer, user + "," + user + "," + delta, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prefix := []json.RawMessage{json.RawMessage(user), json.RawMessage(tc.history)}
			observed := []byte(`{"input":[` + tc.sent + `]}`)
			require.Equal(t, tc.ok, openAIWSOnlyMissingAssistantMessages(observed, prefix, []json.RawMessage{json.RawMessage(delta)}))
		})
	}
}

func BenchmarkOpenAIWSContinuityPolicy(b *testing.B) {
	for _, name := range []string{"disabled", "enabled"} {
		b.Run(name, func(b *testing.B) {
			s, repo := continuityService()
			if name == "disabled" {
				delete(repo.values, SettingKeyOpenAIWSContinuity)
			}
			ctx := b.Context()
			s.settingService.openAIWSContinuityPolicy(ctx)
			b.ReportAllocs()
			for b.Loop() {
				_ = s.settingService.openAIWSContinuityPolicy(ctx)
			}
		})
	}
}

// Includes the real eligibility loop and a synthetic in-memory scheduler
// list. Network and database latency are deliberately outside this benchmark.
func BenchmarkOpenAIWSContinuityConnection(b *testing.B) {
	for _, tc := range []struct {
		name     string
		accounts int
	}{{"disabled", 0}, {"one", 1}, {"pool", 132}} {
		b.Run(tc.name, func(b *testing.B) {
			s, repo := continuityService()
			if tc.accounts == 0 {
				delete(repo.values, SettingKeyOpenAIWSContinuity)
			}
			accounts := make([]Account, tc.accounts)
			for i := range accounts {
				accounts[i] = *continuityAccount()
				accounts[i].ID = int64(i + 1)
			}
			s.accountRepo = schedulerTestOpenAIAccountRepo{accounts: accounts}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
			c.Request.Header.Set("User-Agent", "codex_cli_rs/0.120.0")
			c.Request.Header.Set("Session_id", "session")
			ctx := context.WithValue(b.Context(), openAIAgentRecoveryContextKey{}, continuityRequest())
			require.Equal(b, tc.accounts > 0, wsContinuity(s.WithOpenAIWSContinuity(ctx, c, nil)).turn)
			b.ReportAllocs()
			for b.Loop() {
				s.WithOpenAIWSContinuity(ctx, c, nil)
			}
		})
	}
}

type slowContinuityRepo struct {
	*panelRateLimitSettingRepo
	started, release chan struct{}
	once             sync.Once
}

func (r *slowContinuityRepo) GetValue(ctx context.Context, key string) (string, error) {
	value, err := r.panelRateLimitSettingRepo.GetValue(ctx, key)
	first := false
	r.once.Do(func() { first = true; close(r.started) })
	if !first {
		return value, err
	}
	select {
	case <-r.release:
		return value, err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func TestOpenAIWSContinuityCacheCancellation(t *testing.T) {
	for _, cancelLeader := range []bool{true, false} {
		s, repo := continuityService()
		blocked := &slowContinuityRepo{panelRateLimitSettingRepo: repo, started: make(chan struct{}), release: make(chan struct{})}
		s.settingService.settingRepo = blocked
		ctx, cancel := context.WithCancel(t.Context())
		leader, waiter := t.Context(), ctx
		if cancelLeader {
			leader, waiter = waiter, leader
		}
		out := make(chan OpenAIWSContinuitySettings, 2)
		go func() { out <- s.settingService.openAIWSContinuityPolicy(leader) }()
		<-blocked.started
		go func() { out <- s.settingService.openAIWSContinuityPolicy(waiter) }()
		cancel()
		select {
		case p := <-out:
			require.Zero(t, p)
		case <-time.After(500 * time.Millisecond):
			t.Error("canceled request blocked by settings read")
		}
		close(blocked.release)
		require.True(t, (<-out).TurnRecovery, "cancellation must not poison the cache")
		require.True(t, s.settingService.openAIWSContinuityPolicy(t.Context()).TurnRecovery)
		require.Equal(t, 1, repo.getValueCalls)
	}
}

func TestOpenAIWSContinuityCacheAdminSave(t *testing.T) {
	s, repo := continuityService()
	blocked := &slowContinuityRepo{panelRateLimitSettingRepo: repo, started: make(chan struct{}), release: make(chan struct{})}
	s.settingService.settingRepo = blocked
	out := make(chan OpenAIWSContinuitySettings, 1)
	go func() { out <- s.settingService.openAIWSContinuityPolicy(t.Context()) }()
	<-blocked.started
	// First read already captured "enabled". The save must wake its waiters
	// and make that old result ineligible for publication.
	require.NoError(t, s.settingService.SetOpenAIWSContinuity(t.Context(), OpenAIWSContinuitySettings{}))
	select {
	case p := <-out:
		require.Zero(t, p)
	case <-time.After(500 * time.Millisecond):
		t.Error("admin save did not release waiting request")
	}
	close(blocked.release)
	require.Zero(t, s.settingService.openAIWSContinuityPolicy(t.Context()))
	require.Equal(t, 2, repo.getValueCalls)
}
