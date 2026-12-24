//go:build unit

package service

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func dispatchTestService() *OpenAIGatewayService {
	cfg := &config.Config{}
	cfg.Gateway.OpenAIAgentDispatchMode = "enforce"
	cfg.Gateway.OpenAIWS.LossyHistoryRestartEnabled = true
	cfg.Gateway.OpenAIWS.ClientHistoryRecoveryEnabled = true
	return &OpenAIGatewayService{cfg: cfg, settingService: NewSettingService(&codexPolicyMigrationRepoStub{values: map[string]string{
		SettingKeyOpenAI409OmitEncryptedHistoryEnabled: "true",
		SettingKeyOpenAI400OmitEncryptedHistoryEnabled: "true",
	}}, cfg)}
}

const dispatchTestGoal = `{"type":"message","role":"user","content":"verify the new goal"}`
const dispatchTestOne = `{"type":"agent_message","recipient":"child","author":"parent","content":[{"type":"encrypted_content","encrypted_content":"synthetic-A"}]}`
const dispatchTestTwo = `{"type":"agent_message","recipient":"other","author":"parent","content":[{"type":"input_text","text":"synthetic-B"}]}`
const dispatchTestResult = `{"type":"function_call","name":"read","arguments":"{}","call_id":"call_one"},{"type":"function_call_output","call_id":"call_one","output":"done once"}`

func dispatchTestBody(input ...string) []byte {
	return []byte(`{"model":"gpt-6-astra","input":[` + strings.Join(input, ",") + `]}`)
}

func TestAgentDispatchFingerprint(t *testing.T) {
	original := dispatchTestBody(dispatchTestGoal, dispatchTestOne, dispatchTestResult, dispatchTestTwo)
	d := inspectOpenAIAgentDispatch(original)
	require.NotNil(t, d)
	require.Equal(t, 2, d.agents)
	for _, tc := range []struct {
		name   string
		body   []byte
		intact bool
	}{
		{"same", original, true},
		{"nested", []byte(`{"type":"response.create","response":` + string(original) + "}"), true},
		{"escaped", bytes.ReplaceAll(original, []byte("agent_message"), []byte(`agent\u005fmessage`)), true},
		{"recipient", bytes.ReplaceAll(original, []byte("child"), []byte("other")), false},
		{"author", bytes.ReplaceAll(original, []byte("parent"), []byte("other")), false},
		{"content", bytes.ReplaceAll(original, []byte("synthetic-A"), []byte("synthetic-B")), false},
		{"type", bytes.ReplaceAll(original, []byte("agent_message"), []byte("message")), false},
		{"reordered", dispatchTestBody(dispatchTestGoal, dispatchTestTwo, dispatchTestResult, dispatchTestOne), false},
		{"extra", dispatchTestBody(dispatchTestGoal, dispatchTestOne, dispatchTestResult, dispatchTestTwo, dispatchTestTwo), false},
		{"lost", dispatchTestBody(dispatchTestGoal, dispatchTestOne, dispatchTestResult), false},
		{"lost_result", dispatchTestBody(dispatchTestGoal, dispatchTestOne, dispatchTestTwo), false},
		{"swapped_call", bytes.ReplaceAll(original, []byte("call_one"), []byte("call_other")), false},
		{"repeat_result", dispatchTestBody(dispatchTestGoal, dispatchTestOne, dispatchTestResult, dispatchTestResult, dispatchTestTwo), false},
		{"empty", dispatchTestBody(), false},
	} {
		t.Run(tc.name, func(t *testing.T) { require.Equal(t, tc.intact, d.intact(tc.body)) })
	}
	for _, text := range []string{"", " ", "继续", "继续处理", "Continue the same task", "<environment_context>ignored</environment_context>", "<turn_aborted>"} {
		require.NotNil(t, inspectOpenAIAgentDispatch(dispatchTestBody(dispatchTestOne, `{"role":"user","content":"`+text+`"}`)))
	}
	require.Nil(t, inspectOpenAIAgentDispatch(dispatchTestBody(dispatchTestOne, dispatchTestGoal)))
}

func TestAgentDispatchVerifiedParent(t *testing.T) {
	for _, which := range []string{"match", "no_record", "unconfirmed", "failed", "conflict", "expired", "change_before_write", "other_group", "other_key", "other_model", "conflicting_headers", "no_principal", "no_parent", "body_changed", "only_old"} {
		t.Run(which, func(t *testing.T) {
			svc := dispatchTestService()
			_, c, account := issue715WSManager(t, svc, context.Background())
			c.Request.Header.Set("x-openai-subagent", "worker")
			c.Request.Header.Set("x-codex-parent-thread-id", "verified-parent")
			key, group := int64(715), int64(715)
			parentHash, _ := deriveOpenAISessionHashes("verified-parent")
			model := "gpt-6-astra"
			body := []byte(issue715OpaqueBody)
			producer := svc.WithOpenAIAgentMessageRecovery(context.Background(), c, body, parentHash, model)
			k := openAIAgentRecoveryFromContext(producer).keys[0]
			req, e := http.NewRequest(http.MethodPost, "https://native.example/v1/responses", bytes.NewReader(body))
			require.NoError(t, e)
			finish, e := svc.prepareOpenAIAgentRecoveryAttempt(producer, account, req)
			require.NoError(t, e)
			finish(true)
			original := svc.agentMessageRecovery.bindings[k]
			require.NotZero(t, original.accountID)
			ctx := context.Background()
			switch which {
			case "no_record":
				delete(svc.agentMessageRecovery.bindings, k)
			case "unconfirmed":
				v := original
				v.pending = "pending"
				svc.agentMessageRecovery.bindings[k] = v
				var stop context.CancelFunc
				ctx, stop = context.WithTimeout(ctx, 30*time.Millisecond)
				defer stop()
			case "failed":
				v := original
				v.failed = true
				svc.agentMessageRecovery.bindings[k] = v
			case "conflict":
				v := original
				v.conflicted = true
				svc.agentMessageRecovery.bindings[k] = v
			case "expired":
				v := original
				v.expiresAt = time.Now().Add(-time.Minute)
				svc.agentMessageRecovery.bindings[k] = v
			case "other_group":
				group++
			case "other_key":
				key++
			case "other_model":
				model = "gpt-6.2-sol"
			case "conflicting_headers":
				c.Request.Header.Set("x-codex-turn-metadata", `{"parent_thread_id":"other"}`)
			case "no_parent":
				c.Request.Header.Del("x-codex-parent-thread-id")
			case "body_changed":
				body = bytes.ReplaceAll(body, []byte("fixture-opaque-reference"), []byte("different"))
			case "only_old":
				body = dispatchTestBody(gjson.Get(issue715OpaqueBody, "input.0").Raw, dispatchTestGoal)
			}
			c.Set("api_key", &APIKey{ID: key, GroupID: &group})
			if which != "no_principal" {
				SetOpenAIWSRecoveryPrincipal(c, 42, key)
			}
			ctx = WithOpenAIGuardianParentAffinity(ctx, c, body, model)
			ctx = svc.WithOpenAIAgentMessageRecovery(ctx, c, body, "child-session", model)
			r := openAIAgentRecoveryFromContext(ctx)
			switch which {
			case "match", "change_before_write":
				require.NotNil(t, r.owner)
				require.NotNil(t, r.dispatchParent)
				require.Empty(t, r.known)
				require.Equal(t, account.ID, r.owner.accountID)
				require.Error(t, svc.checkOpenAIAgentRecoveryAccount(ctx, &Account{ID: 5}))
				if which == "change_before_write" {
					delete(svc.agentMessageRecovery.bindings, k)
				}
				finish, e := svc.prepareOpenAIAgentRecoveryAttempt(ctx, account, req)
				if which == "match" {
					require.NoError(t, e)
					finish(true)
					require.Equal(t, original, svc.agentMessageRecovery.bindings[k])
					require.NotZero(t, svc.agentMessageRecovery.bindings[r.keys[0]].accountID)
				} else {
					require.Error(t, e)
				}
			case "conflict", "unconfirmed", "failed":
				require.True(t, r.conflict || r.lookupErr != nil)
				require.Error(t, svc.checkOpenAIAgentRecoveryAccount(ctx, account))
			default:
				require.Nil(t, r.owner)
				require.Nil(t, r.dispatchParent)
			}
		})
	}
}

func TestAgentDispatchRefusesModifiedWire(t *testing.T) {
	for _, kind := range []string{"http", "ws", "ws_after_rebuild"} {
		t.Run(kind, func(t *testing.T) {
			svc := dispatchTestService()
			manager, c, account := issue715WSManager(t, svc, context.Background())
			defer manager.abort()
			src := dispatchTestBody(dispatchTestGoal, dispatchTestOne, dispatchTestTwo)
			broken := dispatchTestBody(dispatchTestGoal, dispatchTestOne)
			var err error
			if kind == "http" {
				ctx := svc.WithOpenAIAgentMessageRecovery(context.Background(), c, src, "session", "gpt-6-astra")
				require.True(t, OpenAIAgentRecoveryNoReplay(ctx))
				require.False(t, OpenAIAgentToolResultCanFailover(ctx, &UpstreamFailoverError{RequestRejected: true}))
				req, e := http.NewRequest(http.MethodPost, "https://native.example/v1/responses", bytes.NewReader(broken))
				require.NoError(t, e)
				_, err = svc.prepareOpenAIAgentRecoveryAttempt(ctx, account, req)
				require.Nil(t, openAIAgentRecoveryFromContext(ctx).delivery)
			} else {
				if kind == "ws_after_rebuild" {
					openAIAgentRecoveryFromContext(manager.ctx).omittedHistory = true
				}
				prepared, e := manager.prepareReadable(account, src)
				require.NoError(t, e)
				require.True(t, inspectOpenAIAgentDispatch(src).intact(prepared))
				err = manager.beginSocket(account, src, broken, "wss://native.example/v1/responses", http.Header{}, "ctx_pool")
			}
			var refusal *OpenAIAgentRecoveryError
			require.ErrorAs(t, err, &refusal)
			require.Equal(t, 409, refusal.HTTPStatus())
			require.Equal(t, "encrypted_agent_recovery_dispatch_integrity", refusal.ClientCode())
			require.NotContains(t, err.Error(), "synthetic")
		})
	}
}

func TestAgentDispatchDoesNotDiscardFences(t *testing.T) {
	for _, scenario := range []string{"owner", "two_owners", "pending", "failed", "conflicted", "lookup", "duplicate_field", "no_session", "provider_state", "missing_owner", "different_group", "different_key", "different_session", "different_model"} {
		t.Run(scenario, func(t *testing.T) {
			svc := dispatchTestService()
			_, c, account := issue715WSManager(t, svc, context.Background())
			issue715LearnRoute(t, svc, account, issue715OpaqueBody)
			item := gjson.Get(issue715OpaqueBody, "input.0").Raw
			second := strings.Replace(item, "fixture-opaque-reference", "fixture-new", 1)
			body := dispatchTestBody(dispatchTestGoal, item)
			group, key := int64(715), int64(715)
			model, session := "gpt-6-astra", "fixture-session"
			switch scenario {
			case "two_owners":
				issue715LearnRoute(t, svc, &Account{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}, string(dispatchTestBody(second)))
				body = dispatchTestBody(dispatchTestGoal, item, second)
			case "no_session":
				session = ""
			case "provider_state":
				body = append([]byte(`{"conversation":{"id":"example"},`), body[1:]...)
			case "duplicate_field":
				body = bytes.Replace(body, []byte(`"recipient":`), []byte(`"recipient":"other","recipient":`), 1)
			case "different_group":
				group++
			case "different_key":
				key++
			case "different_session":
				session += "2"
			case "different_model":
				model = "gpt-6.2-sol"
			}
			c.Set("api_key", &APIKey{ID: key, GroupID: &group})
			ctx := svc.WithOpenAIAgentMessageRecovery(context.Background(), c, body, session, model)
			r := openAIAgentRecoveryFromContext(ctx)
			require.True(t, r.protectsDispatch())
			switch scenario {
			case "pending", "failed", "conflicted":
				k := r.keys[0]
				binding := svc.agentMessageRecovery.bindings[k]
				if scenario == "pending" {
					binding.pending = "unconfirmed"
				}
				binding.failed = scenario == "failed"
				binding.conflicted = scenario == "conflicted"
				svc.agentMessageRecovery.bindings[k] = binding
			case "lookup":
				r.lookupErr = openAIAgentRecoveryError("store_unavailable")
			case "missing_owner":
				delete(svc.agentMessageRecovery.bindings, r.keys[0])
			}
			_, unchanged, changed := svc.PrepareOpenAILossyHistoryRestart(ctx, c, body, session, model)
			require.False(t, changed)
			require.Equal(t, body, unchanged)
			_, restored := svc.RestoreOpenAIReadableShadow(ctx, c, body, session)
			require.Equal(t, body, restored)
			_, clean, changed, err := svc.PrepareOpenAI409ReadableContinuation(ctx, c, body, session, model)
			require.False(t, changed)
			require.Equal(t, body, clean)
			switch scenario {
			case "two_owners", "lookup", "no_session", "provider_state", "duplicate_field":
				require.Error(t, err)
			case "owner":
				require.NoError(t, err)
				require.True(t, r.ownerBindingRequired())
				require.Error(t, svc.checkOpenAIAgentRecoveryAccount(ctx, &Account{ID: 2}))
			case "different_key", "different_session", "different_model", "different_group":
				require.NoError(t, err)
				require.Nil(t, r.owner)
				require.Empty(t, r.known)
			default:
				require.NoError(t, err)
				req, e := http.NewRequest(http.MethodPost, "https://native.example/v1/responses", bytes.NewReader(body))
				require.NoError(t, e)
				req.Header.Set("Authorization", "Bearer fixture")
				_, e = svc.prepareOpenAIAgentRecoveryAttempt(ctx, account, req)
				require.Error(t, e)
			}
			for _, reason := range []string{"owner_unavailable", "route_changed", "owner_rate_limited", "owner_conflict", "wire_changed", "store_unavailable"} {
				_, after, changed, _ := svc.TryRebuildOpenAI409History(ctx, c, body, session, model, openAIAgentRecoveryError(reason))
				require.False(t, changed)
				require.Equal(t, body, after)
			}
		})
	}
}
func TestAgentDispatchTerminalOutcomeOnce(t *testing.T) {
	for _, tc := range []struct {
		name      string
		delivered bool
		want      string
	}{
		{"success_then_deferred_failure", true, "transport_completed"},
		{"failure_then_late_success", false, "completion_unconfirmed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sink, restore := captureStructuredLog(t)
			defer restore()
			svc := dispatchTestService()
			_, c, account := issue715WSManager(t, svc, context.Background())
			body := dispatchTestBody(dispatchTestGoal, dispatchTestOne)
			ctx := svc.WithOpenAIAgentMessageRecovery(context.Background(), c, body, "session", "gpt-6-astra")
			req, err := http.NewRequest(http.MethodPost, "https://native.example/v1/responses", bytes.NewReader(body))
			require.NoError(t, err)
			finish, err := svc.prepareOpenAIAgentRecoveryAttempt(ctx, account, req)
			require.NoError(t, err)
			finish(tc.delivered)
			finish(!tc.delivered)
			finish(false)
			sink.mu.Lock()
			defer sink.mu.Unlock()
			var terminal []string
			for _, ev := range sink.events {
				if ev == nil || ev.Message != "openai.agent_dispatch" {
					continue
				}
				for _, key := range []string{"body", "digest", "content", "encrypted_content", "api_key", "account_id", "session", "author", "recipient"} {
					require.NotContains(t, ev.Fields, key)
				}
				status, _ := ev.Fields["outcome"].(string)
				switch status {
				case "transport_completed", "completion_unconfirmed":
					terminal = append(terminal, status)
				}
			}
			require.Equal(t, []string{tc.want}, terminal)
		})
	}
}
