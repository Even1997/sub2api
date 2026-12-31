//go:build unit

package handler

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/securityaudit"
	"github.com/Wei-Shaw/sub2api/internal/service"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const (
	continuityBoth   = `{"turn_recovery":true,"history_recovery":true}`
	continuityGoal   = `{"role":"user","content":"Check the project status: task 472"}`
	continuityCall   = `{"type":"function_call","call_id":"call_once","name":"lookup","arguments":"{\"project\":9007199254740993}","status":"completed"}`
	continuityOutput = `{"type":"function_call_output","call_id":"call_once","output":"lookup marker 937"}`
	continuityAnswer = `{"role":"assistant","content":"previous answer"}`
)

// All cases use the same disabled legacy moderation policy. Its constructor
// starts long-lived workers and a 100k-entry queue. Keep one per test binary,
// while prompt audit, identities, account stores and billing stay per socket.
var continuityModeration = sync.OnceValue(func() *service.ContentModerationService {
	settings := &contentModerationHandlerSettingRepo{values: map[string]string{service.SettingKeyRiskControlEnabled: "true"}}
	return service.NewContentModerationService(settings, &contentModerationHandlerTestRepo{}, nil, nil, nil, nil, nil, nil)
})

type continuitySocket struct {
	*openAIWSPassthroughHandlerHarness
	mu           sync.Mutex
	frames       []string
	accounts     *readableWSAccounts
	refusals     int
	backupWrites int
}

func newContinuitySocket(t *testing.T, client *redis.Client, policy string, respond func(int) []string) *continuitySocket {
	t.Helper()
	return newContinuitySocketWithChecks(t, client, policy, respond, continuityChecks{})
}

type continuityChecks struct {
	slots                    *childSlotCache
	session, principalChange string
	reconnectKey             string
	desktop                  bool
	rejectFirstAccount       bool
	backup                   bool
	enforceDispatch          bool
	metadata, window         string
	limit                    int
	keys                     *wsRevalidationKeyRepoStub
	prompt                   *recoveredWSAuditPrompt
}

func newContinuitySocketWithChecks(t *testing.T, client *redis.Client, policy string, respond func(int) []string, checks continuityChecks) *continuitySocket {
	t.Helper()
	socket := &continuitySocket{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if checks.rejectFirstAccount && req.Header.Get("Authorization") == "Bearer test-only" {
			socket.mu.Lock()
			socket.refusals++
			socket.mu.Unlock()
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		conn, err := coderws.Accept(w, req, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow()
		conn.SetReadLimit(16 << 20)
		for {
			_, frame, err := conn.Read(req.Context())
			if err != nil {
				return
			}
			socket.mu.Lock()
			socket.frames = append(socket.frames, string(frame))
			if req.Header.Get("Authorization") == "Bearer backup" {
				socket.backupWrites++
			}
			n := len(socket.frames)
			socket.mu.Unlock()
			events := respond(n)
			if len(events) == 0 {
				return
			} // accepted, reply lost
			for _, event := range events {
				if event == "" || conn.Write(req.Context(), coderws.MessageText, []byte(event)) != nil {
					return
				}
			}
		}
	}))
	t.Cleanup(server.Close)
	headers := http.Header{"Session_id": {"continuity-session"}, "Thread-Id": {"continuity-thread"}, "User-Agent": {"codex_cli_rs/0.120.0"}}
	if checks.session != "" {
		headers.Set("session_id", checks.session)
	}
	if checks.metadata != "" {
		headers.Set("x-codex-turn-metadata", checks.metadata)
	}
	if checks.window != "" {
		headers.Set("x-codex-window-id", checks.window)
	}
	var auth func(*service.APIKey, *config.Config) *service.APIKeyService
	if checks.keys != nil {
		headers.Set("Authorization", "Bearer sk-handler-cyber-test")
		auth = func(k *service.APIKey, cfg *config.Config) *service.APIKeyService {
			k.Status, k.UserID = service.StatusActive, k.User.ID
			k.User.Concurrency = 1
			k.Group = &service.Group{ID: *k.GroupID, Platform: service.PlatformOpenAI, Status: service.StatusActive, Hydrated: true}
			checks.keys.set(k)
			return service.NewAPIKeyService(checks.keys, nil, nil, nil, nil, nil, cfg)
		}
	}
	socket.openAIWSPassthroughHandlerHarness = newOpenAIWSHarnessAt(t, "/v1/responses", continuityModeration(), server.URL, headers,
		map[string]string{
			service.SettingKeyCyberSessionBlockEnabled:             "false",
			service.SettingKeyOpenAI409OmitEncryptedHistoryEnabled: "true",
			service.SettingKeyOpenAI400OmitEncryptedHistoryEnabled: "true",
			service.SettingKeyOpenAIWSContinuity:                   policy,
		}, repository.NewGatewayCache(client), func(k *service.APIKey) {
			k.AllowLongContext = true
			k.ContextTokenLimit = checks.limit
			switch checks.principalChange {
			case "other_user":
				k.User.ID++
			case "other_key":
				k.ID++
			case "other_group":
				(*k.GroupID)++
			}
		},
		func(h *OpenAIGatewayHandler) {
			h.gatewayService.UseLoopbackWSPoolForTest(uint16(server.Listener.Addr().(*net.TCPAddr).Port))
			if checks.slots != nil {
				h.cfg = &config.Config{}
				h.concurrencyHelper = NewConcurrencyHelper(service.NewConcurrencyService(checks.slots), SSEPingFormatComment, time.Millisecond)
				h.cfg.Gateway.Scheduling.StickySessionMaxWaiting = 1
				h.cfg.Gateway.Scheduling.StickySessionWaitTimeout = time.Second
			}
			if checks.desktop {
				h.gatewayService.UseDesktopWSForTest()
			}
			if checks.prompt != nil {
				h.securityAuditCoordinator = securityaudit.NewCoordinator(securityaudit.NewLegacyModerationAdapter(h.contentModerationService), checks.prompt)
			}
		}, auth,
		func(a *service.Account, cfg *config.Config, _ *service.HTTPUpstream, repo *service.AccountRepository) {
			a.Type = service.AccountTypeOAuth
			a.Credentials = map[string]any{"access_token": "test-only", "plan_type": "plus"}
			a.Extra = map[string]any{"openai_oauth_responses_websockets_v2_mode": "ctx_pool", "openai_oauth_responses_websockets_v2_enabled": true, "codex_fingerprint_mode": "off"}
			cfg.Gateway.OpenAIWS.OAuthEnabled = true
			if checks.enforceDispatch {
				cfg.Gateway.OpenAIAgentDispatchMode = "enforce"
			}
			cfg.JWT.Secret = checks.reconnectKey
			if cfg.JWT.Secret == "" {
				cfg.JWT.Secret = strings.Repeat("x", 32)
			}
			cfg.Gateway.OpenAIWS.ClientHistoryRecoveryEnabled = true
			cfg.Gateway.OpenAIWS.IngressInterTurnIdleTimeoutSeconds = 15
			cfg.Gateway.MaxAccountSwitches = 2
			socket.accounts = &readableWSAccounts{issue600SwitchRepo: &issue600SwitchRepo{&openAIWSFailoverHandlerAccountRepoStub{accounts: []service.Account{*a}}}}
			if checks.rejectFirstAccount || checks.backup {
				backup := *a
				backup.ID, backup.Priority = a.ID+1, a.Priority+10
				backup.Credentials = map[string]any{"access_token": "backup", "plan_type": "plus"}
				socket.accounts.accounts = append(socket.accounts.accounts, backup)
			}
			*repo = socket.accounts
		})
	t.Cleanup(func() { issue600Finish(t, socket.openAIWSPassthroughHandlerHarness, headers) })
	return socket
}

func continuityCompleted(n int, output string) string {
	return fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_continuity_%d","status":"completed","model":"gpt-6.3-astra","output":[%s],"usage":{"input_tokens":19,"output_tokens":5}}}`, n, output)
}

func continuityFrame(input, previous, window, instructions string) string {
	frame := map[string]any{"type": "response.create", "store": false, "model": "gpt-6.3-astra",
		"client_metadata": map[string]string{"x-codex-window-id": window},
		"tools":           []any{map[string]any{"type": "function", "name": "lookup", "parameters": map[string]any{"type": "object", "properties": map[string]any{}}}},
		"input":           json.RawMessage("[" + input + "]")}
	if instructions != "" {
		frame["instructions"] = instructions
	}
	if previous != "" {
		frame["previous_response_id"] = previous
	}
	raw, _ := json.Marshal(frame)
	return string(raw)
}

func (s *continuitySocket) send(t *testing.T, body string) string {
	t.Helper()
	issue715WSSend(t, s.clientConn, body)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	for {
		_, data, err := s.clientConn.Read(ctx)
		require.NoError(t, err)
		switch gjson.GetBytes(data, "type").Str {
		case "response.completed":
			select {
			case usage := <-s.usageLogs:
				require.Equal(t, 19, usage.InputTokens)
				require.Equal(t, 5, usage.OutputTokens)
			case <-ctx.Done():
				t.Fatal("missing usage for completed turn")
			}
			return "completed"
		case "error":
			return gjson.GetBytes(data, "error.code").Str
		}
	}
}

func (s *continuitySocket) received() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.frames...)
}

func TestDesktopTransportVerifiedResults(t *testing.T) {
	clients := issue805Redis(t)
	for _, test := range []struct{ name, input, window string }{
		{"match", continuityOutput, "A"},
		{"implicit_model", continuityOutput, "A"},
		{"window_header", continuityOutput, "A"},
		{"wrong_call", strings.Replace(continuityOutput, "call_once", "call_wrong", 1), "A"},
		{"wrong_kind", strings.Replace(continuityOutput, "function_call_output", "custom_tool_call_output", 1), "A"},
		{"duplicate", continuityOutput + "," + continuityOutput, "A"},
		{"window", continuityOutput, "B"},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := clients()
			require.NoError(t, client.FlushDB(t.Context()).Err())
			checks := continuityChecks{desktop: true}
			if test.name == "window_header" {
				checks.window = "A"
			}
			socket := newContinuitySocketWithChecks(t, client, continuityBoth, func(n int) []string {
				if n == 1 {
					return []string{continuityCompleted(n, continuityCall)}
				}
				return []string{continuityCompleted(n, continuityAnswer)}
			}, checks)
			require.Equal(t, "completed", socket.send(t, continuityFrame(continuityGoal, "", "A", "")))
			frame := continuityFrame(test.input, "", test.window, "")
			if test.name == "implicit_model" {
				frame = strings.Replace(frame, `"model":"gpt-6.3-astra",`, "", 1)
				require.False(t, gjson.Get(frame, "model").Exists())
			}
			if test.name == "window_header" {
				frame = strings.Replace(frame, `"client_metadata":{"x-codex-window-id":"A"},`, "", 1)
				require.False(t, gjson.Get(frame, "client_metadata").Exists())
			}
			status := socket.send(t, frame)
			if test.name != "match" && test.name != "implicit_model" && test.name != "window_header" {
				require.NotEqual(t, "completed", status)
				require.Len(t, socket.received(), 1)
				return
			}
			require.Equal(t, "completed", status)
			frames := socket.received()
			require.Len(t, frames, 2)
			require.Equal(t, "resp_continuity_1", gjson.Get(frames[1], "previous_response_id").Str)
			require.Equal(t, 1, strings.Count(frames[1], "lookup marker 937"))
			require.Equal(t, "encrypted_agent_recovery_tool_already_submitted", socket.send(t, continuityFrame(continuityOutput, "resp_continuity_1", "A", "")))
			require.Len(t, socket.received(), 2)
		})
	}
}

func TestOpenAIWSContinuity(t *testing.T) {
	clients := issue805Redis(t)
	const instruction = "Report the project status for the current lookup."
	for _, tc := range []struct {
		name, policy, first, delta, window, instructions, want string
	}{
		{"disabled", "", continuityCall, continuityOutput, "B", instruction, "encrypted_agent_recovery_wire_changed"},
		{"http_only", httpContinuityPolicy, continuityCall, continuityOutput, "B", instruction, "encrypted_agent_recovery_wire_changed"},
		{"normal", continuityBoth, continuityCall, continuityOutput, "A", instruction, "completed"},
		{"window", continuityBoth, continuityCall, continuityOutput, "B", instruction, "completed"},
		{"fresh_goal", continuityBoth, continuityCall, continuityGoal + "," + continuityOutput, "B", "", "completed"},
		{"generic_task", continuityBoth, continuityCall, continuityOutput, "B", "keep task", "encrypted_agent_recovery_tool_goal_required"},
		{"instructions_only", continuityBoth, continuityCall, continuityOutput, "B", "You are Codex, a coding agent based on GPT-6.", "encrypted_agent_recovery_tool_goal_required"},
		{"missing_goal", continuityBoth, continuityCall, continuityOutput, "B", "", "encrypted_agent_recovery_tool_goal_required"},
		{"already_answered", continuityBoth, continuityAnswer, continuityGoal + "," + continuityAnswer, "B", "", "encrypted_agent_recovery_wire_changed"},
		{"wrong_call_no_goal", continuityBoth, continuityCall, strings.Replace(continuityOutput, "call_once", "call_wrong", 1), "B", "", "encrypted_agent_recovery_wire_changed"},
		{"wrong_kind_no_goal", continuityBoth, continuityCall, strings.Replace(continuityOutput, "function_call_output", "custom_tool_call_output", 1), "B", "", "encrypted_agent_recovery_wire_changed"},
		{"wrong_call", continuityBoth, continuityCall, strings.Replace(continuityOutput, "call_once", "call_wrong", 1), "B", instruction, "encrypted_agent_recovery_wire_changed"},
		{"full_input", continuityBoth, continuityAnswer, continuityGoal + "," + continuityAnswer + `,{"role":"user","content":"Explain status 937"}`, "B", instruction, "completed"},
		{"new_instructions", continuityBoth, continuityAnswer, `{"role":"user","content":"Explain status 937"}`, "A", "Give details", "completed"},
		{"lost_reply", continuityBoth, continuityCall, continuityOutput, "B", instruction, "encrypted_agent_recovery_result_unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := clients()
			require.NoError(t, client.FlushDB(context.Background()).Err())
			socket := newContinuitySocket(t, client, tc.policy, func(n int) []string {
				if n == 1 {
					return []string{continuityCompleted(n, tc.first)}
				}
				if tc.name == "lost_reply" {
					return nil
				}
				return []string{continuityCompleted(n, continuityAnswer)}
			})
			require.Equal(t, "completed", socket.send(t, continuityFrame(continuityGoal, "", "A", instruction)))
			status := socket.send(t, continuityFrame(tc.delta, "resp_continuity_1", tc.window, tc.instructions))
			require.Equal(t, tc.want, status, socket.requestLogs.All())
			frames := socket.received()
			if status != "completed" && tc.name != "lost_reply" {
				require.Len(t, frames, 1)
				return
			}
			require.Len(t, frames, 2)
			wire := frames[1]
			if tc.name == "normal" {
				require.Equal(t, "resp_continuity_1", gjson.Get(wire, "previous_response_id").Str)
				require.Len(t, gjson.Get(wire, "input").Array(), 1)
				return
			}
			require.False(t, gjson.Get(wire, "previous_response_id").Exists())
			require.Equal(t, 1, strings.Count(wire, "937"))
			if tc.first == continuityCall {
				require.Equal(t, 1, strings.Count(wire, "9007199254740993"))
				if tc.name != "fresh_goal" {
					require.NotContains(t, wire, "task 472")
				}
			} else {
				require.Equal(t, 1, strings.Count(wire, "task 472"))
				require.Equal(t, 1, strings.Count(wire, "previous answer"))
			}
			if status == "completed" {
				require.Equal(t, "completed", socket.send(t, continuityFrame(`{"role":"user","content":"Explain your answer."}`, "resp_continuity_2", tc.window, tc.instructions)))
				frames = socket.received()
				require.Len(t, frames, 3)
				require.Equal(t, "resp_continuity_2", gjson.Get(frames[2], "previous_response_id").Str)
				require.NotContains(t, frames[2], "lookup marker")
			}
		})
	}
}

func TestOpenAIWSContinuityHistory(t *testing.T) {
	clients := issue805Redis(t)
	for _, tc := range []struct{ name, policy, extra, goal, want string }{
		{"off", "", `{"type":"agent_message","encrypted_content":"test_cipher"}`, continuityGoal, "encrypted_agent_recovery_owner_conflict"},
		{"opaque", continuityBoth, `{"type":"agent_message","encrypted_content":"test_cipher"}`, continuityGoal, "completed"},
		{"parts_only", continuityBoth, `{"type":"agent_message","id":"amsg_fixture","author":"/root","recipient":"/root/worker","content":[{"type":"encrypted_content","encrypted_content":"test_cipher"}]}`, continuityGoal, "completed"},
		{"parts_with_search", continuityBoth, `{"type":"agent_message","author":"worker","content":[{"type":"input_text","text":"retained text"},{"type":"encrypted_content","encrypted_content":"test_cipher"}]},{"type":"web_search_call","status":"completed","id":"s1","action":{"type":"search","query":"last search"}}`, continuityGoal, "completed"},
		{"parts_ambiguous", continuityBoth, `{"type":"agent_message","content":[{"type":"encrypted_content","encrypted_content":"test_cipher","extra":"unknown"}]}`, continuityGoal, "encrypted_agent_recovery_owner_conflict"},
		{"search", continuityBoth, `{"type":"agent_message","encrypted_content":"test_cipher","content":"retained text"},{"type":"web_search_call","status":"completed","id":"s1","action":{"type":"search","query":"last search"}}`, continuityGoal, "completed"},
		{"ambiguous_search", continuityBoth, `{"type":"agent_message","encrypted_content":"test_cipher"},{"type":"web_search_call","status":"completed","id":"call_once","action":{"type":"search","query":"last search"}}`, continuityGoal, "encrypted_agent_recovery_owner_conflict"},
		{"unknown_search_data", continuityBoth, `{"type":"agent_message","encrypted_content":"test_cipher"},{"type":"web_search_call","status":"completed","id":"s1","action":{"type":"search","query":"last search","unhandled":"additional data"}}`, continuityGoal, "encrypted_agent_recovery_owner_conflict"},
		{"no_task", continuityBoth, `{"type":"agent_message","encrypted_content":"test_cipher"}`, `{"role":"user","content":"继续"}`, "encrypted_agent_recovery_tool_goal_required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := clients()
			require.NoError(t, client.FlushDB(context.Background()).Err())
			socket := newContinuitySocket(t, client, tc.policy, func(n int) []string { return []string{continuityCompleted(n, continuityAnswer)} })
			frame := continuityFrame(strings.Join([]string{tc.extra, continuityCall, continuityOutput, tc.goal}, ","), "", "A", "Summarize")
			got := socket.send(t, frame)
			require.Equal(t, tc.want, got, socket.requestLogs.All())
			frames := socket.received()
			if got != "completed" {
				require.Empty(t, frames)
				return
			}
			require.Len(t, frames, 1)
			require.NotContains(t, frames[0], "test_cipher")
			require.Contains(t, frames[0], "unverified data")
			require.Contains(t, frames[0], "9007199254740993")
			require.Contains(t, frames[0], "lookup marker 937")
			require.Contains(t, frames[0], "task 472")
			if tc.name == "search" || tc.name == "parts_with_search" {
				require.Contains(t, frames[0], "retained text")
				require.Contains(t, frames[0], "last search")
			}
			for _, item := range gjson.Get(frames[0], "input").Array() {
				require.NotContains(t, item.Get("type").Str, "call")
			}
		})
	}
}

// A reconnect can end with a complete result batch instead of a repeated
// user prompt. Only an unambiguous, still-unanswered task can supply its goal.
func TestOpenAIWSContinuityReportedBatch(t *testing.T) {
	clients := issue805Redis(t)
	const cipher = `{"type":"agent_message","encrypted_content":"test_cipher"}`
	for _, tc := range []struct {
		name, input string
		accept      bool
	}{
		{"task_before_batch", strings.Join([]string{cipher, continuityGoal, continuityCall, continuityOutput}, ","), true},
		{"split_pair", strings.Join([]string{cipher, continuityCall, continuityGoal, continuityOutput}, ","), false},
		{"answer_after_goal", strings.Join([]string{cipher, continuityGoal, continuityAnswer, continuityCall, continuityOutput}, ","), false},
		{"opaque_after_goal", strings.Join([]string{continuityGoal, cipher, continuityCall, continuityOutput}, ","), false},
		{"no_goal", strings.Join([]string{cipher, continuityCall, continuityOutput}, ","), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := clients()
			require.NoError(t, client.FlushDB(t.Context()).Err())
			socket := newContinuitySocket(t, client, continuityBoth, func(n int) []string { return []string{continuityCompleted(n, continuityAnswer)} })
			got := socket.send(t, continuityFrame(tc.input, "", "A", ""))
			frames := socket.received()
			if !tc.accept {
				require.NotEqual(t, "completed", got)
				require.Empty(t, frames)
				return
			}
			require.Equal(t, "completed", got)
			require.Len(t, frames, 1)
			for _, text := range []string{"task 472", "lookup marker 937", "9007199254740993"} {
				require.Equal(t, 1, strings.Count(frames[0], text))
			}
			require.NotContains(t, frames[0], "test_cipher")
			require.Contains(t, frames[0], "unverified data")
			for _, item := range gjson.Get(frames[0], "input").Array() {
				require.NotContains(t, item.Get("type").Str, "call")
			}
		})
	}
}

func continuityBatch(n int) (string, string) {
	var calls, results []string
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("call_batch_%d", i)
		calls = append(calls, strings.Replace(continuityCall, "call_once", id, 1))
		results = append(results, strings.Replace(continuityOutput, "call_once", id, 1))
	}
	return strings.Join(calls, ","), strings.Join(results, ",")
}

func TestOpenAIWSContinuityBatch(t *testing.T) {
	clients := issue805Redis(t)
	const goal = "Report all project statuses for this batch."
	for _, name := range []string{"eight", "partial", "duplicate", "wrong_id", "stale_call", "third_turn", "done_only", "terminal_excludes", "wrong_arguments", "same_result_twice", "shared_proof_pending", "shared_proof_conflict", "shared_proof_replaced", "shared_proof_failed", "shared_proof_lost", "shared_owner_changed", "shared_owner_lost", "mixed_pool", "turn_off", "custom"} {
		t.Run(name, func(t *testing.T) {
			client := clients()
			require.NoError(t, client.FlushDB(context.Background()).Err())
			calls, results := continuityBatch(8)
			switch name {
			case "partial":
				_, results = continuityBatch(7)
			case "duplicate":
				results = strings.Replace(results, "call_batch_6", "call_batch_0", 1)
			case "wrong_arguments":
				results = strings.ReplaceAll(calls, "9007199254740993", "9007199254740992") + "," + results
			case "custom":
				calls = strings.ReplaceAll(strings.ReplaceAll(calls, `"function_call"`, `"custom_tool_call"`), `"arguments"`, `"input"`)
				results = strings.ReplaceAll(results, "function_call_output", "custom_tool_call_output")
			}
			policy := continuityBoth
			if name == "turn_off" {
				policy = strings.Replace(policy, `"turn_recovery":true`, `"turn_recovery":false`, 1)
			}
			socket := newContinuitySocket(t, client, policy, func(n int) []string {
				callTurn := 1
				if name == "third_turn" {
					callTurn = 2
				}
				if n != callTurn {
					return []string{continuityCompleted(n, continuityAnswer)}
				}
				if name == "done_only" || name == "terminal_excludes" {
					var events []string
					for i, item := range gjson.Parse("[" + calls + "]").Array() {
						events = append(events, fmt.Sprintf(`{"type":"response.output_item.done","output_index":%d,"item":%s}`, i, item.Raw))
					}
					final := ""
					if name == "terminal_excludes" {
						final = continuityAnswer
					}
					return append(events, continuityCompleted(n, final))
				}
				return []string{continuityCompleted(n, calls)}
			})
			require.Equal(t, "completed", socket.send(t, continuityFrame(continuityGoal, "", "A", goal)))
			prior := 1
			if name == "stale_call" || name == "third_turn" {
				require.Equal(t, "completed", socket.send(t, continuityFrame(`{"role":"user","content":"Find the remaining projects."}`, "resp_continuity_1", "A", goal)))
				prior++
			}
			prev := fmt.Sprintf("resp_continuity_%d", prior)
			switch name {
			case "wrong_id":
				prev = "resp_foreign"
			case "mixed_pool":
				socket.accounts.mu.Lock()
				other := socket.accounts.accounts[0]
				other.ID++
				other.Extra = map[string]any{service.OpenAISIWCEnabledKey: true}
				socket.accounts.accounts = append(socket.accounts.accounts, other)
				socket.accounts.mu.Unlock()
			case "shared_proof_pending", "shared_proof_conflict", "shared_proof_replaced", "shared_proof_failed", "shared_proof_lost":
				keys, err := client.Keys(t.Context(), "openai_tool_provenance:v1:*").Result()
				require.NoError(t, err)
				require.Len(t, keys, 8)
				replacement := map[string]string{"shared_proof_pending": "pending:late", "shared_proof_conflict": "conflict", "shared_proof_replaced": `{"version":1,"call":"another"}`}
				// The terminal frame can reach the client before the commit CAS.
				require.Eventually(t, func() bool {
					return strings.HasPrefix(client.Get(t.Context(), keys[7]).Val(), "local:")
				}, 2*time.Second, 5*time.Millisecond)
				replacement["shared_proof_failed"] = "failed"
				if name == "shared_proof_lost" {
					require.NoError(t, client.Del(t.Context(), keys[7]).Err())
				} else {
					require.NoError(t, client.Set(t.Context(), keys[7], replacement[name], time.Minute).Err())
				}
			case "shared_owner_changed", "shared_owner_lost":
				key := fmt.Sprintf("openai:response:%x", sha256.Sum256([]byte(prev)))
				if name == "shared_owner_changed" {
					require.NoError(t, socket.gatewayCache.SetSessionAccountID(t.Context(), 4301, key, 12345, time.Minute))
				} else {
					require.NoError(t, socket.gatewayCache.DeleteSessionAccountID(t.Context(), 4301, key))
				}
			}
			got := socket.send(t, continuityFrame(results, prev, "B", goal))
			frames := socket.received()
			switch name {
			case "eight", "third_turn", "done_only", "same_result_twice", "custom":
				require.Equal(t, "completed", got, socket.requestLogs.All())
				require.Len(t, frames, prior+1)
				wire := frames[prior]
				require.NotContains(t, wire, "task 472")
				require.NotContains(t, wire, "previous_response_id")
				require.Equal(t, 8, strings.Count(wire, "lookup marker 937"))
				require.Equal(t, 8, strings.Count(wire, "9007199254740993"))
				for i := 0; i < 8; i++ {
					require.Equal(t, 2, strings.Count(wire, fmt.Sprintf("call_batch_%d", i)))
				}
				if name == "same_result_twice" {
					require.NotEqual(t, "completed", socket.send(t, continuityFrame(results, prev, "C", goal)))
					require.Len(t, socket.received(), prior+1)
				}
			default:
				require.NotEqual(t, "completed", got)
				require.Len(t, frames, prior)
			}
		})
	}
}

func TestOpenAIWSContinuityReconnect(t *testing.T) {
	clients := issue805Redis(t)
	checks := continuityChecks{}
	first := newContinuitySocketWithChecks(t, clients(), continuityBoth, func(n int) []string {
		return []string{continuityCompleted(n, continuityCall)}
	}, checks)
	require.Equal(t, "completed", first.send(t, continuityFrame(continuityGoal, "", "A", "Look up status")))
	_ = first.clientConn.CloseNow()
	next := newContinuitySocketWithChecks(t, clients(), continuityBoth, func(n int) []string {
		return []string{continuityCompleted(n+1, continuityAnswer)}
	}, checks)
	frame := continuityFrame(continuityOutput, "resp_continuity_1", "B", "Summarize the project status")
	require.Equal(t, "completed", next.send(t, frame))
	require.Len(t, next.received(), 1)
	require.Contains(t, next.received()[0], "9007199254740993")
	require.Contains(t, next.received()[0], "lookup marker 937")
	require.False(t, gjson.Get(next.received()[0], "previous_response_id").Exists())
}

func TestOpenAIWSContinuityReconnectBoundaries(t *testing.T) {
	clients := issue805Redis(t)
	for _, name := range []string{
		"desktop", "no_pointer", "custom", "out_of_order", "partial", "wrong_type", "wrong_id",
		"no_goal", "other_session", "other_key", "other_user", "other_group", "other_model", "wrong_response",
		"tampered", "expired", "rotated_key", "no_key", "oversized", "disabled", "claimed", "parallel", "lost_reply",
		"duplicate", "thread_changed", "route_rotated", "item_done", "incomplete", "producer_disabled", "new_prompt", "audit_rebuilt",
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			client := clients()
			require.NoError(t, client.FlushDB(ctx).Err())
			checks := continuityChecks{desktop: name == "desktop"}
			call, output := continuityCall, continuityOutput
			const goal = "Summarize the project status"
			previous, instructions := "resp_continuity_1", goal
			switch name {
			case "out_of_order", "partial":
				call, output = continuityBatch(2)
				results := gjson.Parse("[" + output + "]").Array()
				output = results[1].Raw
				if name == "out_of_order" {
					output += "," + results[0].Raw
				}
			case "custom":
				call = strings.Replace(strings.Replace(call, "function_call", "custom_tool_call", 1), "arguments", "input", 1)
				output = strings.Replace(output, "function_call_output", "custom_tool_call_output", 1)
			case "no_pointer":
				output, previous, instructions = continuityGoal+","+output, "", ""
			case "new_prompt":
				output, previous, instructions = output+","+continuityGoal, "", ""
			case "duplicate":
				output += "," + output
				previous = ""
			case "incomplete":
				output = strings.Replace(output, `"output":`, `"status":"in_progress","output":`, 1)
			case "wrong_type":
				output = strings.Replace(output, "function_call_output", "custom_tool_call_output", 1)
			case "wrong_id":
				output = strings.Replace(output, "call_once", "call_other", 1)
			case "wrong_response":
				previous = "resp_different"
			case "no_goal":
				instructions = "You are Codex, a coding agent"
			case "no_key":
				checks.reconnectKey = "short"
			case "oversized":
				call = strings.Replace(call, "9007199254740993", strings.Repeat("9", 28000), 1)
			case "audit_rebuilt":
				call = strings.Replace(call, "project", recoveredWSAuditCanary, 1)
			}
			producerPolicy := continuityBoth
			if name == "producer_disabled" {
				producerPolicy = `{"turn_recovery":true}`
			}
			first := newContinuitySocketWithChecks(t, client, producerPolicy, func(n int) []string {
				if name == "item_done" {
					return []string{`{"type":"response.output_item.done","output_index":0,"item":` + call + `}`, continuityCompleted(n, "")}
				}
				if n == 1 {
					return []string{continuityCompleted(n, call)}
				}
				return []string{continuityCompleted(n, continuityAnswer)}
			}, checks)
			require.Equal(t, "completed", first.send(t, continuityFrame(continuityGoal, "", "A", "Look up status")))
			if name == "claimed" {
				require.Equal(t, "completed", first.send(t, continuityFrame(output, previous, "A", "Look up status")))
			}
			_ = first.clientConn.CloseNow()
			keys, err := client.Keys(ctx, "openai_tool_provenance:v1:*").Result()
			require.NoError(t, err)
			require.NotEmpty(t, keys)
			for _, key := range keys {
				raw, err := client.Get(ctx, key).Result()
				require.NoError(t, err)
				require.NotContains(t, raw, "9007199254740993")
				require.NotContains(t, raw, "lookup")
				require.NotContains(t, raw, "call_once")
				require.NotContains(t, raw, "test-only")
				require.NotContains(t, raw, recoveredWSAuditCanary)
				require.Positive(t, client.PTTL(ctx, key).Val())
				require.LessOrEqual(t, client.PTTL(ctx, key).Val(), 30*time.Minute)
				if name == "tampered" {
					head, ciphertext, ok := strings.Cut(raw, ".")
					require.True(t, ok)
					require.NoError(t, client.Set(ctx, key, head+"."+ciphertext[1:], time.Minute).Err())
				}
				if name == "expired" {
					require.NoError(t, client.PExpire(ctx, key, 0).Err())
				}
			}
			policy := continuityBoth
			switch name {
			case "rotated_key":
				checks.reconnectKey = strings.Repeat("y", 32)
			case "other_user", "other_key", "other_group":
				checks.principalChange = name
			case "other_session":
				checks.session = "session-two"
			case "disabled":
				policy = ""
			case "audit_rebuilt":
				checks.prompt = &recoveredWSAuditPrompt{deny: true}
				checks.prompt.evaluator = securityaudit.NewGuardEvaluator(checks.prompt, &recoveredWSAuditStore{}, securityaudit.NewAtomicMetrics())
				checks.prompt.armed.Store(true)
			}
			newNode := func() *continuitySocket {
				return newContinuitySocketWithChecks(t, clients(), policy, func(n int) []string {
					if name == "lost_reply" {
						return nil
					}
					return []string{continuityCompleted(n+2, continuityAnswer)}
				}, checks)
			}
			next := newNode()
			frame := continuityFrame(output, previous, "B", instructions)
			if name == "route_rotated" {
				next.accounts.mu.Lock()
				next.accounts.accounts[0].Credentials = map[string]any{"plan_type": "plus", "access_token": "changed"}
				next.accounts.mu.Unlock()
			}
			if name == "thread_changed" {
				frame = strings.Replace(frame, `"client_metadata":{`, `"client_metadata":{"thread_id":"another-task",`, 1)
			}
			if name == "other_model" {
				frame = strings.ReplaceAll(frame, "gpt-6.3-astra", "gpt-5.4")
			}
			if name == "parallel" {
				other := newNode()
				issue715WSSend(t, next.clientConn, frame)
				issue715WSSend(t, other.clientConn, frame)
				var outcomes []string
				for _, node := range []*continuitySocket{next, other} {
					event := issue715WSRead(t, node.clientConn)
					outcomes = append(outcomes, gjson.GetBytes(event, "response.status").Str+gjson.GetBytes(event, "error.code").Str)
				}
				require.ElementsMatch(t, []string{"completed", "encrypted_agent_recovery_tool_already_submitted"}, outcomes)
				require.Equal(t, 1, len(next.received())+len(other.received()))
				return
			}
			code := next.send(t, frame)
			switch name {
			case "audit_rebuilt":
				require.NotContains(t, frame, recoveredWSAuditCanary)
				require.Equal(t, "prompt_guard_blocked", code)
				require.Equal(t, int32(1), checks.prompt.restored.Load())
				require.True(t, checks.prompt.private.Load())
				require.Empty(t, next.received())
				require.Empty(t, client.Keys(ctx, "openai_ws_repair:*").Val())
				return
			case "desktop", "custom", "no_pointer", "out_of_order", "item_done", "new_prompt":
				require.Equal(t, "completed", code)
				require.Len(t, next.received(), 1)
				wire := next.received()[0]
				require.NotContains(t, wire, "Look up status")
				require.Contains(t, wire, "9007199254740993")
				require.Equal(t, strings.Count(output, "lookup marker"), strings.Count(wire, "lookup marker"))
				for _, item := range gjson.Get(wire, "input").Array() {
					require.NotContains(t, item.Get("type").Str, "call")
				}
			case "lost_reply":
				require.Equal(t, "encrypted_agent_recovery_result_unknown", code)
				require.Len(t, next.received(), 1)
			default:
				require.NotEqual(t, "completed", code)
				require.Empty(t, next.received())
				return
			}
			retry := newNode()
			require.Equal(t, "encrypted_agent_recovery_tool_already_submitted", retry.send(t, frame))
			require.Empty(t, retry.received())
		})
	}
}

func TestOpenAIWSContinuityAcrossNodes(t *testing.T) {
	clients := issue805Redis(t)
	for _, name := range []string{"history", "window"} {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, clients().FlushDB(t.Context()).Err())
			body := continuityFrame(continuityCall+","+continuityOutput+`,{"type":"agent_message","encrypted_content":"opaque-history"},`+continuityGoal, "", "A", "Report the status")
			base := 0
			if name == "window" {
				body = continuityFrame(continuityOutput, "resp_continuity_1", "B", "Summarize the project status")
				base = 2
			}
			var nodes []*continuitySocket
			for range 2 {
				node := newContinuitySocket(t, clients(), continuityBoth, func(n int) []string {
					if name == "window" && n == 1 {
						return []string{continuityCompleted(n, continuityCall)}
					}
					return []string{continuityCompleted(n, continuityAnswer)}
				})
				if name == "window" {
					require.Equal(t, "completed", node.send(t, continuityFrame(continuityGoal, "", "A", "Look up status")))
				}
				nodes = append(nodes, node)
			}
			for _, node := range nodes {
				issue715WSSend(t, node.clientConn, body)
			}
			var codes []string
			for _, node := range nodes {
				ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
				_, event, err := node.clientConn.Read(ctx)
				cancel()
				require.NoError(t, err)
				if gjson.GetBytes(event, "type").Str == "response.completed" {
					codes = append(codes, "ok")
				} else {
					codes = append(codes, gjson.GetBytes(event, "error.code").Str)
				}
			}
			if name == "window" {
				// Two distinct deliveries of the same ID revoke both receipts.
				require.ElementsMatch(t, []string{"encrypted_agent_recovery_owner_conflict", "encrypted_agent_recovery_owner_conflict"}, codes)
				require.Equal(t, base, len(nodes[0].received())+len(nodes[1].received()))
				keys, err := clients().Keys(t.Context(), "openai_ws_repair:*").Result()
				require.NoError(t, err)
				require.Empty(t, keys)
				return
			}
			require.ElementsMatch(t, []string{"ok", "encrypted_agent_recovery_tool_already_submitted"}, codes)
			require.Equal(t, base+1, len(nodes[0].received())+len(nodes[1].received()))
			keys, err := clients().Keys(t.Context(), "openai_ws_repair:*").Result()
			require.NoError(t, err)
			require.Len(t, keys, 1)
			raw, err := clients().Get(t.Context(), keys[0]).Result()
			require.NoError(t, err)
			require.Len(t, raw, 64)
			require.NotContains(t, raw, "lookup marker")
		})
	}
}

func TestOpenAIWSContinuityLongHistory(t *testing.T) {
	clients := issue805Redis(t)
	for _, n := range []int{2, 67, 214} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			calls, results := continuityBatch(n)
			socket := newContinuitySocket(t, clients(), continuityBoth, func(n int) []string { return []string{continuityCompleted(n, continuityAnswer)} })
			body := continuityFrame(calls+","+results+`,{"type":"agent_message","encrypted_content":"opaque-history"},`+continuityGoal, "", "A", "Report the status")
			require.Equal(t, "completed", socket.send(t, body))
			frames := socket.received()
			require.Len(t, frames, 1)
			require.Equal(t, n, strings.Count(frames[0], "lookup marker 937"))
			require.Equal(t, n, strings.Count(frames[0], "9007199254740993"))
			require.NotContains(t, frames[0], "opaque-history")
		})
	}
}

func TestOpenAIWSContinuityAfterRepair(t *testing.T) {
	clients := issue805Redis(t)
	const goal = "Summarize the current lookup."
	for _, name := range []string{"same_window", "paired_resend", "paired_reconnect", "store_omitted", "reconnect", "history_and_new_call", "paired_history", "thread_changed", "late_replay"} {
		t.Run(name, func(t *testing.T) {
			client := clients()
			require.NoError(t, client.FlushDB(t.Context()).Err())
			respond := func(n int) []string {
				if n == 1 {
					return []string{continuityCompleted(n, continuityCall)}
				}
				return []string{continuityCompleted(n, continuityAnswer)}
			}
			socket := newContinuitySocket(t, client, continuityBoth, respond)
			input := continuityGoal
			if name == "history_and_new_call" {
				calls, results := continuityBatch(2)
				input = calls + "," + results + `,{"type":"agent_message","encrypted_content":"opaque-history"},` + continuityGoal
			}
			require.Equal(t, "completed", socket.send(t, continuityFrame(input, "", "A", goal)))
			frame := continuityFrame(continuityOutput, "resp_continuity_1", "B", goal)
			if name == "thread_changed" {
				frame = strings.Replace(frame, `"client_metadata":{`, `"client_metadata":{"thread_id":"different-task",`, 1)
				require.NotEqual(t, "completed", socket.send(t, frame))
				require.Len(t, socket.received(), 1)
				return
			}
			require.Equal(t, "completed", socket.send(t, frame), socket.requestLogs.All())
			frames := socket.received()
			require.Len(t, frames, 2)
			require.Equal(t, 1, strings.Count(frames[1], "lookup marker 937"))
			require.NotContains(t, frames[1], "call_batch")
			switch name {
			case "history_and_new_call":
				require.NotContains(t, frames[1], "opaque-history")
				require.Equal(t, 2, strings.Count(frames[1], "call_once"))
				return
			case "paired_history":
				history := continuityCall + "," + continuityOutput + "," + continuityAnswer + "," + continuityGoal
				require.Equal(t, "completed", socket.send(t, continuityFrame(history, "", "B", goal)))
				require.Len(t, socket.received(), 3)
				return
			case "reconnect", "late_replay", "paired_reconnect":
				socket = newContinuitySocket(t, clients(), continuityBoth, func(n int) []string {
					return []string{continuityCompleted(n+2, continuityAnswer)}
				})
			}
			previous := "resp_continuity_2"
			if name == "late_replay" {
				require.Equal(t, "completed", socket.send(t, continuityFrame(continuityGoal, "", "B", goal)))
				previous = "resp_continuity_3"
			}
			before := len(socket.received())
			replay := continuityFrame(continuityOutput, previous, "B", goal)
			if name == "paired_resend" || name == "paired_reconnect" {
				replay = continuityFrame(continuityCall+","+continuityOutput, previous, "B", goal)
			}
			if name == "store_omitted" {
				replay = strings.Replace(replay, `"store":false,`, "", 1)
				require.False(t, gjson.Get(replay, "store").Exists())
			}
			require.Equal(t, "encrypted_agent_recovery_tool_already_submitted", socket.send(t, replay))
			require.Len(t, socket.received(), before)
		})
	}
}

func TestOpenAIWSContinuityRedis(t *testing.T) {
	clients := issue805Redis(t)
	client := clients()
	ctx := t.Context()
	type repairStore interface {
		ClaimOpenAIWSRepair(context.Context, []string, map[string]string, string, time.Duration) (bool, error)
		HasOpenAIWSRepair(context.Context, []string) (bool, error)
		GetOpenAIToolProvenanceBatch(context.Context, []string) (map[string]string, error)
	}
	store := repository.NewGatewayCache(client).(repairStore)
	hash := func(label string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(label))) }
	owner, payload := hash("principal"), hash("input")
	first, second := owner+":"+hash("a"), owner+":"+hash("b")
	other := hash("different principal") + ":" + hash("a")
	claim := func(want bool, batch ...string) {
		t.Helper()
		ok, err := store.ClaimOpenAIWSRepair(ctx, batch, nil, payload, time.Hour)
		require.NoError(t, err)
		require.Equal(t, want, ok)
	}
	claim(true, first)
	claim(false, second, first)
	exists, err := store.HasOpenAIWSRepair(ctx, []string{second})
	require.NoError(t, err)
	require.False(t, exists, "a rejected batch must not burn unused results")
	claim(true, second)
	claim(true, other)
	_, err = store.ClaimOpenAIWSRepair(ctx, []string{first, other}, nil, payload, time.Minute)
	require.Error(t, err)
	_, err = store.ClaimOpenAIWSRepair(ctx, []string{first}, nil, "invalid", time.Minute)
	require.Error(t, err)
	_, err = store.ClaimOpenAIWSRepair(ctx, []string{"bad"}, nil, payload, time.Minute)
	require.Error(t, err)
	_, err = store.HasOpenAIWSRepair(ctx, nil)
	require.Error(t, err)
	keys, err := client.Keys(ctx, "openai_ws_repair:*").Result()
	require.NoError(t, err)
	require.Len(t, keys, 3)
	for _, key := range keys {
		ttl, err := client.PTTL(ctx, key).Result()
		require.NoError(t, err)
		require.Positive(t, ttl)
		require.LessOrEqual(t, ttl, service.OpenAIReadableShadowTTL)
	}

	// One missing slot must not mask an invalid record or a WRONGTYPE
	// command later in the pipeline, including beyond the first batch.
	var batch []string
	for i := range 214 {
		batch = append(batch, owner+":"+hash(fmt.Sprint(i)))
	}
	last := "openai_tool_provenance:v1:{" + owner + "}:" + hash("213")
	require.NoError(t, client.Set(ctx, last, "pending:late", time.Minute).Err())
	records, err := store.GetOpenAIToolProvenanceBatch(ctx, batch)
	require.NoError(t, err)
	require.Len(t, records, len(batch))
	require.Empty(t, records[batch[0]])
	require.Equal(t, "pending:late", records[batch[213]])
	require.NoError(t, client.Set(ctx, last, "", time.Minute).Err())
	_, err = store.GetOpenAIToolProvenanceBatch(ctx, batch)
	require.Error(t, err)
	require.NoError(t, client.Del(ctx, last).Err())
	require.NoError(t, client.LPush(ctx, last, "invalid").Err())
	_, err = store.GetOpenAIToolProvenanceBatch(ctx, batch)
	require.Error(t, err)

	// Change the final record after the last read. Even a stale absence
	// must be rechecked inside the same atomic operation as the claim.
	reject := func(expected map[string]string, proofChanged bool) {
		t.Helper()
		ok, err := store.ClaimOpenAIWSRepair(ctx, batch[:2], expected, payload, time.Minute)
		require.False(t, ok)
		require.Error(t, err)
		require.Equal(t, proofChanged, errors.Is(err, service.ErrOpenAIWSProofChanged))
		used, err := store.HasOpenAIWSRepair(ctx, batch[:2])
		require.NoError(t, err)
		require.False(t, used)
	}
	records[batch[213]] = ""
	reject(records, false) // WRONGTYPE
	reject(map[string]string{other: ""}, false)
	reject(map[string]string{first: strings.Repeat("x", service.OpenAIToolProvenanceMaxBytes+1)}, false)
	for _, late := range []string{"", "failed", "conflict", "pending:other", "local:replaced"} {
		require.NoError(t, client.Set(ctx, last, late, time.Minute).Err())
		reject(records, true)
	}
	require.NoError(t, client.Del(ctx, last).Err())
	receipt := "local:" + hash("delivery")
	records[batch[213]] = receipt
	reject(records, true)
	require.NoError(t, client.Set(ctx, last, receipt, time.Minute).Err())

	// Two clients spending the SAME verified receipt can only submit once.
	start := make(chan struct{})
	results := make(chan bool, 2)
	errs := make(chan error, 2)
	for _, node := range []repairStore{store, repository.NewGatewayCache(clients()).(repairStore)} {
		go func() {
			<-start
			ok, err := node.ClaimOpenAIWSRepair(ctx, batch, records, payload, time.Minute)
			errs <- err
			results <- ok
		}()
	}
	close(start)
	require.ElementsMatch(t, []bool{true, false}, []bool{<-results, <-results})
	require.NoError(t, <-errs)
	require.NoError(t, <-errs)
	keys, err = client.Keys(ctx, "openai_ws_repair:*").Result()
	require.NoError(t, err)
	require.Len(t, keys, 3+len(batch))

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = store.GetOpenAIToolProvenanceBatch(cancelled, batch)
	require.Error(t, err)
	_, err = store.ClaimOpenAIWSRepair(cancelled, []string{first}, nil, payload, time.Minute)
	require.Error(t, err)
}

func TestOpenAIWSContinuityBusy(t *testing.T) {
	clients := issue805Redis(t)
	for _, name := range []string{"wait", "switch"} {
		t.Run(name, func(t *testing.T) {
			client := clients()
			require.NoError(t, client.FlushDB(t.Context()).Err())
			slots := &childSlotCache{}
			slots.userSeq = []bool{true, true, true, true}
			// The test scheduler admits the initial connection directly.
			slots.accountSeq = []bool{false, true}
			if name == "switch" {
				slots.queued = 1
			}
			socket := newContinuitySocketWithChecks(t, client, continuityBoth, func(n int) []string {
				return []string{continuityCompleted(n, continuityAnswer)}
			}, continuityChecks{backup: true, slots: slots})
			require.Equal(t, "completed", socket.send(t, continuityFrame(continuityGoal, "", "A", "")))
			require.Equal(t, "completed", socket.send(t, continuityFrame(`{"role":"user","content":"Explain task 472"}`, "resp_continuity_1", "A", "")))
			frames := socket.received()
			require.Len(t, frames, 2)
			require.Contains(t, frames[1], "Explain task 472")
			if name == "switch" {
				require.Equal(t, 1, socket.backupWrites)
				require.NotContains(t, frames[1], "previous_response_id")
				require.Contains(t, frames[1], "Check the project status")
			} else {
				require.Zero(t, socket.backupWrites)
			}
		})
	}
}

func TestOpenAIWSContinuityAdmission(t *testing.T) {
	clients := issue805Redis(t)
	for _, name := range []string{"audit_rebuilt", "context_limit", "key_revoked", "account_disabled", "credential_changed"} {
		t.Run(name, func(t *testing.T) {
			client := clients()
			require.NoError(t, client.FlushDB(t.Context()).Err())
			const goal = "Check the project status"
			input, output := continuityGoal, continuityCall
			delta, window, instructions := continuityOutput, "B", goal
			checks := continuityChecks{}
			switch name {
			case "audit_rebuilt":
				input = strings.Replace(input, "task 472", recoveredWSAuditCanary, 1)
				output, delta, window, instructions = continuityAnswer, continuityGoal, "A", "Write a summary."
				checks.prompt = &recoveredWSAuditPrompt{deny: true}
				checks.prompt.evaluator = securityaudit.NewGuardEvaluator(checks.prompt, &recoveredWSAuditStore{}, securityaudit.NewAtomicMetrics())
			case "context_limit":
				checks.limit = 512
				output = strings.Replace(output, "9007199254740993", strings.Repeat("123456789", 1200), 1)
			case "key_revoked":
				checks.keys = &wsRevalidationKeyRepoStub{}
			}
			socket := newContinuitySocketWithChecks(t, client, continuityBoth, func(n int) []string {
				return []string{continuityCompleted(n, output)}
			}, checks)
			require.Equal(t, "completed", socket.send(t, continuityFrame(input, "", "A", goal)))
			switch name {
			case "audit_rebuilt":
				checks.prompt.armed.Store(true)
			case "key_revoked":
				checks.keys.set(nil)
			case "account_disabled":
				socket.accounts.disable(9951)
			case "credential_changed":
				socket.accounts.mu.Lock()
				socket.accounts.accounts[0].Credentials = map[string]any{"plan_type": "plus", "access_token": "rotated"}
				socket.accounts.mu.Unlock()
			}
			frame := continuityFrame(delta, "resp_continuity_1", window, instructions)
			require.NotContains(t, frame, recoveredWSAuditCanary)
			issue715WSSend(t, socket.clientConn, frame)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			_, event, err := socket.clientConn.Read(ctx)
			if err == nil {
				require.Contains(t, []string{"error", "response.failed"}, gjson.GetBytes(event, "type").Str, string(event))
			} else {
				require.NotEqual(t, coderws.StatusCode(-1), coderws.CloseStatus(err), err)
			}
			require.Len(t, socket.received(), 1)
			claims, err := client.Keys(t.Context(), "openai_ws_repair:*").Result()
			require.NoError(t, err)
			require.Empty(t, claims)
			if name == "audit_rebuilt" {
				require.Equal(t, "prompt_guard_blocked", gjson.GetBytes(event, "error.code").Str)
				require.Equal(t, int32(1), checks.prompt.restored.Load())
				require.True(t, checks.prompt.private.Load())
				require.Equal(t, int64(4301), checks.prompt.group.Load())
			}
			if name == "context_limit" {
				require.Contains(t, string(event), service.APIKeyContextLengthExceededCode)
			}
		})
	}
}

// Wei-Shaw/sub2api#9208: an upstream can send only an error and leave
// the connection open. A client may then continue with a new complete root.
func TestOpenAIWSContinuityMissingResponse(t *testing.T) {
	clients := issue805Redis(t)
	socket := newContinuitySocket(t, clients(), continuityBoth, func(n int) []string {
		if n == 2 {
			return []string{`{"type":"error","error":{"code":"previous_response_not_found","type":"invalid_request_error","message":"Previous response not found"}}`}
		}
		return []string{continuityCompleted(n, continuityAnswer)}
	})
	const instructions = "Check the current project status."
	require.Equal(t, "completed", socket.send(t, continuityFrame(continuityGoal, "", "A", instructions)))
	require.Equal(t, "previous_response_not_found", socket.send(t, continuityFrame(`{"role":"user","content":"Explain more"}`, "resp_continuity_1", "A", instructions)))
	fresh := continuityFrame(`{"role":"user","content":"Report for project 900."}`, "", "A", instructions)
	issue715WSSend(t, socket.clientConn, fresh)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	_, event, err := socket.clientConn.Read(ctx)
	require.NoError(t, err, "must release this turn without waiting for a trailing event")
	require.Equal(t, "response.completed", gjson.GetBytes(event, "type").Str, string(event))
	require.Len(t, socket.received(), 3)
	require.NotContains(t, socket.received()[2], "task 472")
	require.NotContains(t, socket.received()[2], "Explain more")
	select {
	case usage := <-socket.usageLogs:
		require.Equal(t, 19, usage.InputTokens)
	case <-ctx.Done():
		t.Fatal("new turn did not record usage")
	}
}

// Wei-Shaw/sub2api#9503: a WS declaration and its reference must agree
// after a prewarm, including hyphens in the original at_ UUID.
func TestOpenAIWSContinuityAdditionalTools(t *testing.T) {
	clients := issue805Redis(t)
	const id = "at_01a27eae-8199-71c3-b9ca-174bb9204d26"
	for _, policy := range []string{"", continuityBoth} {
		client := clients()
		require.NoError(t, client.FlushDB(t.Context()).Err())
		socket := newContinuitySocket(t, client, policy, func(n int) []string { return []string{continuityCompleted(n, continuityAnswer)} })
		first := strings.Replace(continuityFrame("", "", "A", ""), `"store":false`, `"store":false,"generate":false`, 1)
		require.Equal(t, "completed", socket.send(t, first))
		items := fmt.Sprintf(`{"type":"additional_tools","id":%q,"role":"developer","tools":[{"type":"function","name":"more","parameters":{"type":"object"}}]},{"type":"item_reference","id":%q},%s`, id, id, continuityGoal)
		require.Equal(t, "completed", socket.send(t, continuityFrame(items, "resp_continuity_1", "A", "")))
		require.Len(t, socket.received(), 2)
		require.Equal(t, 2, strings.Count(socket.received()[1], id), socket.received()[1])
	}
}

// Codex standalone delegation messages (#9214) carry context, not proof
// of a tool execution. The current task must exist independently.
func TestOpenAIWSContinuityDelegation(t *testing.T) {
	clients := issue805Redis(t)
	const named = `{"type":"function_call_output","name":"create_thread","call_id":"","retain_across_windows":true,"output":"delegation 571"}`
	for _, tc := range []struct {
		name, items string
		ok          bool
	}{
		{"delegation", named + "," + continuityGoal, true},
		{"retained_after_task", continuityGoal + "," + strings.Replace(named, "create_thread", "send_message_to_thread", 1), true},
		{"no_task", named, false},
		{"generic_result", strings.Replace(named, "create_thread", "lookup", 1) + "," + continuityGoal, false},
		{"pending", strings.Replace(named, `"call_id":""`, `"status":"in_progress","call_id":""`, 1) + "," + continuityGoal, false},
		{"conflicting_id", strings.Replace(named, `"call_id":""`, `"call_id":"","tool_call_id":"unexpected"`, 1) + "," + continuityGoal, false},
		{"empty_task", named + `,{"role":"user","content":"continue"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := clients()
			require.NoError(t, client.FlushDB(t.Context()).Err())
			socket := newContinuitySocket(t, client, continuityBoth, func(n int) []string { return []string{continuityCompleted(n, continuityAnswer)} })
			require.Equal(t, "completed", socket.send(t, continuityFrame(`{"role":"user","content":"older task"}`, "", "A", "")))
			got := socket.send(t, continuityFrame(tc.items, "resp_continuity_1", "B", ""))
			if !tc.ok {
				require.NotEqual(t, "completed", got)
				require.Len(t, socket.received(), 1)
				return
			}
			require.Equal(t, "completed", got)
			frames := socket.received()
			require.Len(t, frames, 2)
			require.NotContains(t, frames[1], "older task")
			require.NotContains(t, frames[1], "previous_response_id")
			require.Contains(t, frames[1], "task 472")
			require.Equal(t, 1, strings.Count(frames[1], "delegation 571"))
			for _, item := range gjson.Get(frames[1], "input").Array() {
				require.NotEqual(t, "function_call_output", item.Get("type").Str)
			}
		})
	}
}

func TestOpenAIWSContinuityCompleteOutput(t *testing.T) {
	clients := issue805Redis(t)
	for _, name := range []string{"two_messages", "partial_stream", "item_without_done", "failed_after_done"} {
		t.Run(name, func(t *testing.T) {
			client := clients()
			require.NoError(t, client.FlushDB(t.Context()).Err())
			socket := newContinuitySocket(t, client, continuityBoth, func(n int) []string {
				if n == 1 {
					switch name {
					case "partial_stream":
						return []string{`{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"delta":"incomplete output"}`, continuityCompleted(n, "")}
					case "item_without_done":
						return []string{`{"type":"response.output_item.added","output_index":0,"item":{"type":"message","id":"msg_1","role":"assistant","content":[]}}`, continuityCompleted(n, "")}
					case "failed_after_done":
						return []string{`{"type":"response.output_item.done","output_index":0,"item":` + continuityCall + `}`, `{"type":"response.failed","response":{"id":"resp_continuity_1","status":"failed","error":{"code":"invalid_input"}}}`}
					}
				}
				return []string{continuityCompleted(n, fmt.Sprintf(`{"role":"assistant","content":"answer %d"}`, n))}
			})
			first := continuityFrame(continuityGoal, "", "A", "original")
			if name == "failed_after_done" {
				issue715WSSend(t, socket.clientConn, first)
				ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
				defer cancel()
				_, item, err := socket.clientConn.Read(ctx)
				require.NoError(t, err)
				require.Equal(t, "response.output_item.done", gjson.GetBytes(item, "type").Str)
				require.Equal(t, "response.failed", gjson.GetBytes(issue715WSRead(t, socket.clientConn), "type").Str)
				require.NotEqual(t, "completed", socket.send(t, continuityFrame(continuityOutput, "resp_continuity_1", "B", "Report results")))
				require.Len(t, socket.received(), 1)
				key := fmt.Sprintf("openai:response:%x", sha256.Sum256([]byte("resp_continuity_1")))
				_, err = socket.gatewayCache.GetSessionAccountID(t.Context(), 4301, key)
				require.ErrorIs(t, err, service.ErrStickySessionNotFound, "failed response must never claim a shared binding")
				return
			}
			require.Equal(t, "completed", socket.send(t, first))
			previous := "resp_continuity_1"
			if name == "two_messages" {
				require.Equal(t, "completed", socket.send(t, continuityFrame(`{"role":"user","content":"next question"}`, previous, "A", "original")))
				previous = "resp_continuity_2"
			}
			got := socket.send(t, continuityFrame(`{"role":"user","content":"compare the replies"}`, previous, "A", "Summarize answers"))
			if name != "two_messages" {
				require.NotEqual(t, "completed", got, "partial history must never be silently replayed")
				require.Len(t, socket.received(), 1)
				return
			}
			require.Equal(t, "completed", got)
			frames := socket.received()
			require.Len(t, frames, 3)
			for _, text := range []string{"task 472", "answer 1", "next question", "answer 2", "compare the replies"} {
				require.Equal(t, 1, strings.Count(frames[2], text))
			}
		})
	}
}

func TestOpenAIWSContinuityWindowMetadata(t *testing.T) {
	clients := issue805Redis(t)
	const goal = "Summarize the project status for this task"
	for _, name := range []string{"embedded", "explicit", "handshake_window", "frame_first"} {
		t.Run(name, func(t *testing.T) {
			client := clients()
			require.NoError(t, client.FlushDB(t.Context()).Err())
			checks := continuityChecks{metadata: `{"window_id":"A","tag":"handshake"}`}
			if name == "handshake_window" {
				checks = continuityChecks{window: "A"}
			}
			socket := newContinuitySocketWithChecks(t, client, continuityBoth, func(n int) []string {
				if n == 1 {
					return []string{continuityCompleted(1, continuityCall)}
				}
				return []string{continuityCompleted(n, continuityAnswer)}
			}, checks)
			frame := func(items, prev, metadata string) string {
				return strings.Replace(continuityFrame(items, prev, "original", goal), `{"x-codex-window-id":"original"}`, metadata, 1)
			}
			first := "{}"
			if name == "frame_first" {
				first = `{"x-codex-turn-metadata":"{\"window_id\":\"X\",\"tag\":\"from-frame\"}"}`
			}
			require.Equal(t, "completed", socket.send(t, frame(continuityGoal, "", first)))
			next := `{"x-codex-turn-metadata":"{\"window_id\":\"B\",\"tag\":\"rollover\"}"}`
			if name == "explicit" {
				next = `{"x-codex-window-id":"B"}`
			}
			require.Equal(t, "completed", socket.send(t, frame(continuityOutput, "resp_continuity_1", next)))
			require.Equal(t, "completed", socket.send(t, frame(continuityGoal, "resp_continuity_2", "{}")))
			frames := socket.received()
			require.Len(t, frames, 3)
			if name == "frame_first" {
				require.Contains(t, frames[0], "from-frame")
			}
			require.NotContains(t, frames[1], "previous_response_id")
			require.Equal(t, 1, strings.Count(frames[1], "lookup marker 937"))
			require.NotContains(t, frames[1], "handshake")
			if name != "explicit" {
				require.Contains(t, frames[1], "rollover")
			}
			require.NotContains(t, frames[2], "handshake")
			require.NotContains(t, frames[2], "rollover")
			require.Equal(t, "B", gjson.Get(frames[2], "client_metadata.x-codex-window-id").Str)
			require.Equal(t, "resp_continuity_2", gjson.Get(frames[2], "previous_response_id").Str)
		})
	}
}

// Once a recovered batch has crossed the write boundary, even a retryable
// provider failure or a lost tail must not cause a second generation.
func TestOpenAIWSContinuityUpstreamFailure(t *testing.T) {
	clients := issue805Redis(t)
	const goal = "Summarize the project lookup for task 937"
	const delta = `{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"delta":"partial answer"}`
	for _, tc := range []struct {
		name   string
		events []string
	}{
		{"partial_disconnect", []string{delta, ""}},
		{"claimed_quota", []string{continuityQuota, ""}},
		{"terminal_failure", []string{`{"type":"response.failed","response":{"id":"resp_bad","status":"failed","error":{"code":"invalid_input"}}}`}},
		{"rate_limit", []string{`{"type":"error","status":429,"error":{"type":"rate_limit_error","code":"rate_limit_exceeded","message":"Rate limit exceeded"}}`, ""}},
		{"bad_request", []string{`{"type":"error","status":400,"error":{"type":"invalid_request_error","code":"unsupported_parameter","message":"Unsupported parameter: 'parallel_tool_calls'."}}`, ""}},
		{"unavailable", []string{`{"type":"error","status":503,"error":{"type":"server_error","code":"server_error","message":"Service unavailable"}}`, ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := clients()
			require.NoError(t, client.FlushDB(t.Context()).Err())
			socket := newContinuitySocketWithChecks(t, client, continuityBoth, func(n int) []string {
				if n == 1 {
					return []string{continuityCompleted(n, continuityCall)}
				}
				return tc.events
			}, continuityChecks{backup: tc.name == "claimed_quota"})
			require.Equal(t, "completed", socket.send(t, continuityFrame(continuityGoal, "", "A", goal)))
			issue715WSSend(t, socket.clientConn, continuityFrame(continuityOutput, "resp_continuity_1", "B", goal))
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			if tc.name == "partial_disconnect" {
				_, message, err := socket.clientConn.Read(ctx)
				require.NoError(t, err)
				require.Equal(t, "partial answer", gjson.GetBytes(message, "delta").Str)
			}
			_, message, err := socket.clientConn.Read(ctx)
			if err != nil {
				require.NoError(t, ctx.Err())
				require.Positive(t, int(coderws.CloseStatus(err)), "a closed socket must have an explicit outcome")
			} else {
				require.Contains(t, []string{"error", "response.failed"}, gjson.GetBytes(message, "type").Str, string(message))
				if tc.name == "partial_disconnect" {
					require.Equal(t, "encrypted_agent_recovery_result_unknown", gjson.GetBytes(message, "error.code").Str)
				}
			}
			require.Len(t, socket.received(), 2)
			require.Equal(t, 1, strings.Count(socket.received()[1], "lookup marker 937"))
			claims, err := client.Keys(ctx, "openai_ws_repair:*").Result()
			require.NoError(t, err)
			require.Len(t, claims, 1)
			key := fmt.Sprintf("openai:response:%x", sha256.Sum256([]byte("resp_bad")))
			_, err = socket.gatewayCache.GetSessionAccountID(ctx, 4301, key)
			require.ErrorIs(t, err, service.ErrStickySessionNotFound)
		})
	}
}

func TestDesktopTransportNextBatch(t *testing.T) {
	clients := issue805Redis(t)
	const goal = "Summarize the current lookup."
	for _, tc := range []string{"full", "full_alias", "partial", "changed", "unknown", "alias_goal", "alias_repeat"} {
		t.Run(tc, func(t *testing.T) {
			client := clients()
			require.NoError(t, client.FlushDB(t.Context()).Err())
			calls, results := continuityBatch(2)
			socket := newContinuitySocketWithChecks(t, client, continuityBoth, func(n int) []string {
				switch n {
				case 1:
					return []string{continuityCompleted(n, continuityCall)}
				case 2:
					return []string{continuityCompleted(n, calls)}
				}
				return []string{continuityCompleted(n, continuityAnswer)}
			}, continuityChecks{desktop: true})
			send := func(input string) string { return socket.send(t, continuityFrame(input, "", "A", goal)) }
			require.Equal(t, "completed", send(continuityGoal))
			require.Equal(t, "completed", send(continuityOutput))
			prefix := continuityGoal + "," + continuityCall + "," + continuityOutput
			input := prefix + "," + calls + "," + results
			switch tc {
			case "full_alias":
				input = prefix + "," + calls + "," + strings.ReplaceAll(results, "call_batch_", "fc_batch_")
			case "partial":
				one, result := continuityBatch(1)
				input = prefix + "," + one + "," + result
			case "changed":
				input = prefix + "," + strings.ReplaceAll(calls, "lookup", "other") + "," + results
			case "unknown":
				input = strings.ReplaceAll(input, "batch_0", "unknown")
			case "alias_goal", "alias_repeat":
				input = continuityCall + "," + strings.ReplaceAll(continuityOutput, "call_once", "fc_once")
				if tc == "alias_goal" {
					input += "," + continuityAnswer + "," + continuityGoal
				}
			}
			status := send(input)
			if tc != "full" && tc != "full_alias" && tc != "alias_goal" {
				require.NotEqual(t, "completed", status)
				require.Len(t, socket.received(), 2)
				return
			}
			require.Equal(t, "completed", status)
			frames := socket.received()
			require.Len(t, frames, 3)
			if tc == "alias_goal" {
				require.Equal(t, `["call_once","call_once"]`, gjson.Get(frames[2], "input.#.call_id").Raw)
				require.Equal(t, 1, strings.Count(frames[2], "lookup marker 937"))
				return
			}
			require.Equal(t, 3, strings.Count(frames[2], "lookup marker 937"))
			require.NotContains(t, frames[2], "fc_batch_")
			require.Equal(t, "encrypted_agent_recovery_tool_already_submitted", send(input))
			require.Len(t, socket.received(), 3)
		})
	}
}

func TestDesktopTransportUnauthorizedBeforeWrite(t *testing.T) {
	socket := newContinuitySocketWithChecks(t, issue805Redis(t)(), continuityBoth, func(n int) []string {
		return []string{continuityCompleted(n, continuityAnswer)}
	}, continuityChecks{desktop: true, rejectFirstAccount: true})
	require.Equal(t, "completed", socket.send(t, continuityFrame(continuityGoal, "", "A", "")))
	require.Len(t, socket.received(), 1)
	socket.mu.Lock()
	defer socket.mu.Unlock()
	require.Equal(t, 1, socket.refusals)
}

const continuityQuota = `{"type":"error","status_code":429,"headers":{},"error":{"type":"usage_limit_reached","message":"The usage limit has been reached","resets_in_seconds":666}}`
const continuityPriorReasoning = `{"type":"reasoning","encrypted_content":"opaque-prior-only","summary":[]}`
const quotaTools = `{"type":"additional_tools","id":"at_01a27eae-8199-71c3-b9ca-174bb9204d26","role":"developer","tools":[{"type":"function","name":"extra_lookup","parameters":{"type":"object"}}]},{"type":"item_reference","id":"at_01a27eae-8199-71c3-b9ca-174bb9204d26"}`

const quotaMixedOutput = `{"type":"function_call_output","call_id":"call_once","output":[{"type":"input_text","text":"lookup marker 937"},{"type":"input_image","image_url":"data:image/png;base64,PRIVATE_IMAGE"}]}`

func TestOpenAIWSContinuityQuotaTools(t *testing.T) {
	clients := issue805Redis(t)
	for _, name := range []string{"declarations", "current_tools", "result", "lite_result", "live_batch", "result_and_goal", "local_receipt", "mixed_result", "result_and_context", "result_alias", "full_history", "metadata"} {
		t.Run(name, func(t *testing.T) {
			client := clients()
			require.NoError(t, client.FlushDB(t.Context()).Err())
			history, answer, delta := continuityGoal, continuityCall, continuityOutput
			switch name {
			case "live_batch":
				answer, _ = continuityBatch(2)
				first := strings.Replace(continuityOutput, "call_once", "call_batch_0", 1)
				second := strings.Replace(continuityOutput, "call_once", "call_batch_1", 1)
				delta = strings.Replace(second, "lookup marker 937", "second "+continuityLongLog(), 1) + "," +
					strings.Replace(first, "lookup marker 937", "first "+continuityLongLog(), 1) + "," + httpContinuityGoal
			case "mixed_result":
				delta = quotaMixedOutput
			case "result_and_context":
				delta += `,{"role":"developer","content":"Use short sentences."}`
			case "result_alias":
				delta = strings.Replace(delta, "call_once", "fc_once", 1)
			case "full_history":
				delta = continuityGoal + "," + continuityCall + "," + continuityOutput
			case "metadata":
				delta = strings.Replace(delta, `"output":`, `"id":"invalid_id","internal_chat_message_metadata_passthrough":{"private":true},"output":`, 1)
			}
			if name == "local_receipt" {
				answer = strings.Replace(answer, `"status":`, `"metadata":{},"status":`, 1)
			}
			if name == "result_and_goal" {
				delta += `,{"role":"user","content":"Explain the project status"}`
			}
			if name == "declarations" {
				history, answer, delta = quotaTools+","+continuityGoal, continuityAnswer, continuityGoal
			}
			if name == "current_tools" {
				answer, delta = continuityAnswer, quotaTools+","+continuityGoal
			}
			socket := newContinuitySocketWithChecks(t, client, continuityBoth, func(n int) []string {
				if n == 1 {
					return []string{continuityCompleted(n, answer)}
				}
				if n == 2 {
					return []string{continuityQuota}
				}
				return []string{continuityCompleted(n, continuityAnswer)}
			}, continuityChecks{backup: true, desktop: true, enforceDispatch: true})
			frame := func(input, prev string) string {
				raw := continuityFrame(input, prev, "A", "")
				if name == "lite_result" {
					raw = strings.Replace(raw, `"client_metadata":{`, `"client_metadata":{"ws_request_header_x_openai_internal_codex_responses_lite":"true",`, 1)
				}
				return raw
			}
			require.Equal(t, "completed", socket.send(t, frame(history, "")))
			require.Equal(t, "completed", socket.send(t, frame(delta, "resp_continuity_1")))
			frames := socket.received()
			require.Len(t, frames, 3)
			require.False(t, gjson.Get(frames[2], "previous_response_id").Exists())
			if name == "declarations" || name == "current_tools" {
				require.Equal(t, 1, strings.Count(frames[2], "extra_lookup"))
				require.NotContains(t, frames[2], "item_reference")
			} else {
				if name == "live_batch" {
					for _, prefix := range []string{"first ", "second "} {
						require.Equal(t, 1, strings.Count(frames[1], prefix+continuityLongLog()))
						require.Equal(t, 1, strings.Count(frames[2], prefix+continuityLongLog()))
					}
					require.NotContains(t, frames[2], "function_call_output")
					require.Contains(t, frames[2], "Summarize the lookup")
				} else {
					assertQuotaHistory(t, frames[2])
				}
				require.NotContains(t, frames[2], "internal_chat_message_metadata_passthrough")
				if name == "result_and_context" {
					require.Equal(t, 1, strings.Count(frames[2], "Use short sentences."))
				}
				if name == "mixed_result" {
					require.NotContains(t, frames[2], "PRIVATE_IMAGE")
					require.Contains(t, frames[2], "attachment")
				}
				if name == "result_and_goal" {
					require.Equal(t, 1, strings.Count(frames[2], "Explain the project status"))
				}
				claims, err := client.Keys(t.Context(), "openai_ws_repair:*").Result()
				require.NoError(t, err)
				if name == "live_batch" {
					require.Len(t, claims, 2)
				} else {
					require.Len(t, claims, 1)
				}
			}
			require.Equal(t, "completed", socket.send(t, frame(continuityGoal, "resp_continuity_3")))
		})
	}
}

func TestOpenAIWSContinuityQuotaCompact(t *testing.T) {
	client := issue805Redis(t)()
	const checkpoint = `{"type":"compaction","id":"cmp_1","encrypted_content":"opaque-prior-only"}`
	opts := continuityChecks{backup: true, desktop: true, enforceDispatch: true}
	producer := newContinuitySocketWithChecks(t, client, continuityBoth, func(n int) []string { return []string{continuityCompleted(n, checkpoint)} }, opts)
	require.Equal(t, "completed", producer.send(t, continuityFrame(continuityGoal+`,{"type":"compaction_trigger"}`, "", "A", "")))
	socket := newContinuitySocketWithChecks(t, client, continuityBoth, func(n int) []string {
		if n == 1 {
			return []string{continuityQuota}
		}
		return []string{continuityCompleted(n, continuityAnswer)}
	}, opts)
	require.Equal(t, "completed", socket.send(t, continuityFrame(checkpoint+`,{"role":"user","content":"继续"}`, "", "A", "")))
	frames := socket.received()
	require.Len(t, frames, 2)
	require.Contains(t, frames[0], "opaque-prior-only")
	require.NotContains(t, frames[1], "opaque-prior-only")
	require.Contains(t, frames[1], "task 472")
	require.Equal(t, 1, socket.backupWrites)
}

func TestOpenAIWSContinuityQuotaInitialToolHistory(t *testing.T) {
	client := issue805Redis(t)()
	socket := newContinuitySocketWithChecks(t, client, continuityBoth, func(n int) []string {
		if n == 1 {
			return []string{continuityQuota}
		}
		if n == 2 {
			return []string{continuityCompleted(n, strings.Replace(continuityCall, "call_once", "call_new", 1))}
		}
		return []string{continuityCompleted(n, continuityAnswer)}
	}, continuityChecks{backup: true, desktop: true, enforceDispatch: true})
	first := strings.Join([]string{continuityGoal, continuityCall, quotaMixedOutput, continuityAnswer, `{"role":"user","content":"Summarize task 472"}`}, ",")
	require.Equal(t, "completed", socket.send(t, continuityFrame(first, "", "A", "")))
	frames := socket.received()
	require.Len(t, frames, 2)
	require.Equal(t, 1, socket.backupWrites)
	require.Contains(t, frames[1], "Summarize task 472")
	require.NotContains(t, frames[1], "PRIVATE_IMAGE")
	assertQuotaHistory(t, frames[1])

	// Only the new call belongs to the replacement. Its result must be
	// accepted once, without re-sending the previous account's work.
	result := strings.NewReplacer("call_once", "call_new", "937", "938").Replace(continuityOutput)
	next := continuityFrame(result, "resp_continuity_2", "A", "")
	require.Equal(t, "completed", socket.send(t, next))
	frames = socket.received()
	require.Len(t, frames, 3)
	require.Equal(t, "resp_continuity_2", gjson.Get(frames[2], "previous_response_id").Str)
	require.Equal(t, 1, strings.Count(frames[2], "lookup marker 938"))
	require.NotContains(t, frames[2], "lookup marker 937")
	// The successful turn advanced the socket to resp_continuity_3.
	// Replaying the old pointer is rejected before a second upstream write.
	require.Equal(t, "encrypted_agent_recovery_owner_conflict", socket.send(t, next))
	require.Len(t, socket.received(), 3)
}

func TestOpenAIWSContinuityQuotaParallelSearch(t *testing.T) {
	socket := newContinuitySocketWithChecks(t, issue805Redis(t)(), continuityBoth, func(n int) []string {
		if n == 1 {
			return []string{continuityQuota}
		}
		return []string{continuityCompleted(n, continuityAnswer)}
	}, continuityChecks{backup: true, desktop: true, enforceDispatch: true})
	result := strings.Replace(continuityOutput, "lookup marker 937", continuityLongLog(), 1)
	body := strings.Join([]string{quotaTools, continuityGoal, continuityCall,
		`{"type":"tool_search_call","call_id":"lookup","status":"completed","arguments":{"query":"fetch libraries"}}`,
		result, `{"type":"tool_search_output","call_id":"lookup","tools":[]}`, httpContinuityGoal}, ",")
	require.Equal(t, "completed", socket.send(t, continuityFrame(body, "", "A", "")))
	frames := socket.received()
	require.Len(t, frames, 2)
	require.Equal(t, 1, socket.backupWrites)
	require.Equal(t, 1, strings.Count(frames[1], continuityLongLog()))
	require.Equal(t, 1, strings.Count(frames[1], "fetch libraries"))
	require.Equal(t, "completed", socket.send(t, continuityFrame(continuityGoal, "resp_continuity_2", "A", "")))
	require.Len(t, socket.received(), 3)
}

func TestOpenAIWSContinuityQuotaCompletedHistory(t *testing.T) {
	client := issue805Redis(t)()
	socket := newContinuitySocketWithChecks(t, client, continuityBoth, func(n int) []string {
		if n == 2 {
			return []string{continuityQuota}
		}
		return []string{continuityCompleted(n, continuityAnswer)}
	}, continuityChecks{backup: true, desktop: true, enforceDispatch: true})
	first := strings.Join([]string{continuityGoal, continuityCall, continuityOutput, continuityAnswer, continuityGoal}, ",")
	require.Equal(t, "completed", socket.send(t, continuityFrame(first, "", "A", "")))
	require.Equal(t, "completed", socket.send(t, continuityFrame(`{"role":"user","content":"next question"}`, "resp_continuity_1", "A", "")))
	frames := socket.received()
	require.Len(t, frames, 3)
	require.Contains(t, frames[2], "next question")
	assertQuotaHistory(t, frames[2])
}

func assertQuotaHistory(t *testing.T, body string) {
	t.Helper()
	require.NotContains(t, body, "Client-reported completed tool history")
	require.NotContains(t, body, "function_call_output")
	require.NotContains(t, body, "opaque-prior-only")
	require.False(t, gjson.Get(body, "previous_response_id").Exists())
	require.Equal(t, 1, strings.Count(body, "lookup marker 937"))
	require.Contains(t, body, "9007199254740993")
	for _, item := range gjson.Get(body, "input").Array() {
		require.NotContains(t, item.Get("type").Str, "call")
	}
}

func TestOpenAIWSContinuityQuota(t *testing.T) {
	clients := issue805Redis(t)
	for _, turn := range []int{1, 3, 8, 10} {
		t.Run(fmt.Sprint(turn), func(t *testing.T) {
			client := clients()
			require.NoError(t, client.FlushDB(t.Context()).Err())
			socket := newContinuitySocketWithChecks(t, client, continuityBoth, func(n int) []string {
				if n == turn {
					return []string{continuityQuota}
				}
				return []string{continuityCompleted(n, continuityAnswer)}
			}, continuityChecks{backup: true, desktop: true, enforceDispatch: true})
			prev := ""
			for n := 1; n <= turn; n++ {
				body := continuityFrame(fmt.Sprintf(`{"role":"user","content":"question-%d"}`, n), prev, "A", "")
				if turn == 3 && n == turn {
					body = strings.Replace(body, `"store":false,`, "", 1)
				}
				if turn == 10 {
					body = strings.Replace(body, `"client_metadata":{`, `"client_metadata":{"ws_request_header_x_openai_internal_codex_responses_lite":"true",`, 1)
				}
				require.Equal(t, "completed", socket.send(t, body))
				prev = fmt.Sprintf("resp_continuity_%d", n)
			}
			frames := socket.received()
			require.Len(t, frames, turn+1)
			last := gjson.Parse(frames[turn])
			require.False(t, last.Get("previous_response_id").Exists())
			require.Equal(t, int64(turn*2-1), last.Get("input.#").Int())
			for i := 0; i < turn; i++ {
				require.Equal(t, fmt.Sprintf("question-%d", i+1), last.Get(fmt.Sprintf("input.%d.content", 2*i)).Str)
				if i > 0 {
					require.Equal(t, "previous answer", last.Get(fmt.Sprintf("input.%d.content", 2*i-1)).Str)
				}
			}
			require.Equal(t, "lookup", last.Get("tools.0.name").Str)
			// The very next delta must bind to the replacement's response.
			newID := fmt.Sprintf("resp_continuity_%d", turn+1)
			next := continuityFrame(continuityGoal, newID, "A", "")
			if turn == 10 {
				require.True(t, last.Get("client_metadata.ws_request_header_x_openai_internal_codex_responses_lite").Bool())
				next = strings.Replace(next, `"client_metadata":{`, `"client_metadata":{"ws_request_header_x_openai_internal_codex_responses_lite":"true",`, 1)
			}
			require.Equal(t, "completed", socket.send(t, next))
			frames = socket.received()
			require.Len(t, frames, turn+2)
			followup := gjson.Parse(frames[turn+1])
			if previous := followup.Get("previous_response_id"); previous.Exists() {
				require.Equal(t, newID, previous.Str)
			} else {
				// A strict non-input change can also require a full create.
				require.Equal(t, int64(turn*2+1), followup.Get("input.#").Int(), followup.Get("input").Raw)
				require.Equal(t, "question-1", followup.Get("input.0.content").Str)
				require.Equal(t, "Check the project status: task 472", followup.Get(fmt.Sprintf("input.%d.content", 2*turn)).Str)
			}
			socket.mu.Lock()
			defer socket.mu.Unlock()
			require.Equal(t, 2, socket.backupWrites)
		})
	}
}

func TestOpenAIWSContinuityQuotaFences(t *testing.T) {
	clients := issue805Redis(t)
	for _, tc := range []struct {
		name, previous, window, policy string
		events                         []string
	}{
		{"no_anchor", "", "A", continuityBoth, []string{continuityQuota}},
		{"window_changed", "resp_continuity_1", "B", continuityBoth, []string{continuityQuota}},
		{"history_off", "resp_continuity_1", "A", `{"turn_recovery":true}`, []string{continuityQuota}},
		{"stored", "resp_continuity_1", "A", continuityBoth, []string{continuityQuota}},
		{"unresolved", "resp_continuity_1", "A", continuityBoth, []string{continuityQuota}},
		{"incomplete_batch", "resp_continuity_1", "A", continuityBoth, []string{continuityQuota}},
		{"result_output", "resp_continuity_1", "A", continuityBoth, []string{`{"type":"response.output_text.delta","delta":"partial"}`, continuityQuota}},
		{"generic", "resp_continuity_1", "A", continuityBoth, []string{`{"type":"error","status":429,"error":{"type":"rate_limit_error","message":"Rate limit exceeded"}}`}},
		{"partial", "resp_continuity_1", "A", continuityBoth, []string{`{"type":"response.output_text.delta","delta":"partial"}`, continuityQuota}},
		{"disconnect", "resp_continuity_1", "A", continuityBoth, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := clients()
			require.NoError(t, client.FlushDB(t.Context()).Err())
			socket := newContinuitySocketWithChecks(t, client, tc.policy, func(n int) []string {
				if n == 1 {
					if tc.name == "incomplete_batch" {
						return []string{continuityCompleted(n, continuityCall+","+strings.Replace(continuityCall, "call_once", "other", 1))}
					}
					if tc.name == "result_output" {
						return []string{continuityCompleted(n, continuityCall)}
					}
					return []string{continuityCompleted(n, continuityAnswer)}
				}
				return tc.events
			}, continuityChecks{backup: true, desktop: true, enforceDispatch: true})
			first, delta := continuityGoal, `{"role":"user","content":"next"}`
			if tc.name == "incomplete_batch" || tc.name == "result_output" {
				delta = continuityOutput
			}
			if tc.name == "unresolved" {
				first = `{"type":"item_reference","id":"msg_external"},` + first
			}
			initial, next := continuityFrame(first, "", "A", ""), continuityFrame(delta, tc.previous, tc.window, "")
			if tc.name == "stored" {
				initial = strings.Replace(initial, `"store":false`, `"store":true`, 1)
				next = strings.Replace(next, `"store":false`, `"store":true`, 1)
			}
			require.Equal(t, "completed", socket.send(t, initial))
			issue715WSSend(t, socket.clientConn, next)
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			if tc.name == "partial" || tc.name == "result_output" {
				_, data, err := socket.clientConn.Read(ctx)
				require.NoError(t, err)
				require.Equal(t, "partial", gjson.GetBytes(data, "delta").Str)
			}
			_, data, err := socket.clientConn.Read(ctx)
			require.NoError(t, ctx.Err())
			if err == nil {
				require.Equal(t, "error", gjson.GetBytes(data, "type").Str)
			} else {
				require.Positive(t, int(coderws.CloseStatus(err)))
			}
			socket.mu.Lock()
			defer socket.mu.Unlock()
			require.Equal(t, 0, socket.backupWrites)
			require.LessOrEqual(t, len(socket.frames), 2)
		})
	}
}

func TestDesktopTransportSSEUnauthorizedBeforeWrite(t *testing.T) {
	var mu sync.Mutex
	var refused, writes int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.Header.Get("Authorization") {
		case "Bearer fixture-token-one":
			mu.Lock()
			refused++
			mu.Unlock()
			w.WriteHeader(http.StatusUnauthorized)
			return
		case "Bearer fixture-token-two":
		default:
			t.Error("unexpected account")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		conn, err := coderws.Accept(w, req, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow()
		_, frame, err := conn.Read(req.Context())
		if err != nil || gjson.GetBytes(frame, "type").Str != "response.create" {
			t.Errorf("missing request on backup: %v", err)
			return
		}
		mu.Lock()
		writes++
		mu.Unlock()
		err = conn.Write(req.Context(), coderws.MessageText, []byte(continuityCompleted(1, continuityAnswer)))
		if err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	h, httpOut := newDesktopSSEQuotaHarness(t, server, issue805Redis(t)(), 2)
	rec := httpContinuityRequest(t, h, true, continuityGoal)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "response.completed")
	require.NotContains(t, rec.Body.String(), "401")
	require.Empty(t, httpOut.bodies)
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, 1, refused)
	require.Equal(t, 1, writes)
}

func newDesktopSSEQuotaHarness(t *testing.T, server *httptest.Server, client *redis.Client, count int) (*OpenAIGatewayHandler, *continuityHTTPUpstream) {
	t.Helper()
	accounts := issue715Accounts()
	for i := range accounts {
		accounts[i].Concurrency = 1
		accounts[i].Extra = map[string]any{"openai_oauth_responses_websockets_v2_mode": "ctx_pool", "openai_oauth_responses_websockets_v2_enabled": true, "openai_oauth_ws_sse_acceleration": true, "codex_fingerprint_mode": "off"}
	}
	httpOut := &continuityHTTPUpstream{}
	h, _ := newHTTPContinuity(t, client, httpOut, httpContinuityPolicy, accounts[:count]...)
	h.cfg.Gateway.OpenAIAgentDispatchMode = "enforce"
	ws := &h.cfg.Gateway.OpenAIWS
	ws.ClientHistoryRecoveryEnabled = true
	ws.Enabled, ws.OAuthEnabled, ws.ResponsesWebsocketsV2 = true, true, true
	h.gatewayService.UseDesktopWSForTest()
	// Identical adjacent deltas are legitimate. The gateway must deliver
	// each exactly once, including on the WS-to-HTTP quota recovery path.
	const deltas = `data: {"type":"response.output_text.delta","sequence_number":1,"delta":"{{"}

data: {"type":"response.output_text.delta","sequence_number":2,"delta":"}"}

data: {"type":"response.output_text.delta","sequence_number":3,"delta":"}"}

`
	const answer = `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"{{}}"}]}`
	h.gatewayService.UseDesktopHTTPForTest(httpOut.recordDesktop, deltas+"data: "+continuityCompleted(2, answer)+"\n\n")
	h.gatewayService.UseLoopbackWSPoolForTest(uint16(server.Listener.Addr().(*net.TCPAddr).Port))
	return h, httpOut
}

func (u *continuityHTTPUpstream) recordDesktop(id int64, body string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.ids = append(u.ids, id)
	u.bodies = append(u.bodies, body)
}

func desktopQuotaToolDelivery(t *testing.T, call string) (*OpenAIGatewayHandler, *continuityHTTPUpstream, string) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow()
		if _, _, err = conn.Read(r.Context()); err != nil {
			t.Error(err)
			return
		}
		if err = conn.Write(r.Context(), coderws.MessageText, []byte(continuityQuota)); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	h, up := newDesktopSSEQuotaHarness(t, server, issue805Redis(t)(), 2)
	h.gatewayService.UseDesktopHTTPForTest(up.recordDesktop, "data: "+continuityCompleted(2, call)+"\n\n")
	history := strings.Join([]string{continuityGoal, continuityCall, continuityOutput, continuityAnswer, httpContinuityGoal}, ",")
	first := httpContinuityRequest(t, h, true, history)
	require.Equal(t, 200, first.Code)
	require.Contains(t, first.Body.String(), "call_after_switch")
	require.Equal(t, []int64{2}, up.ids)
	assertQuotaHistory(t, up.bodies[0])

	h.gatewayService.UseDesktopHTTPForTest(up.recordDesktop, "data: "+continuityCompleted(3, continuityAnswer)+"\n\n")
	return h, up, history
}

func TestDesktopTransportQuotaToolFollowup(t *testing.T) {
	call := strings.Replace(continuityCall, "call_once", "call_after_switch", 1)
	h, up, history := desktopQuotaToolDelivery(t, call)
	// The plugin's next HTTP turn carries native call context. Ensure the
	// normalized call and result stay paired on the replacement account.
	output := strings.NewReplacer("call_once", "call_after_switch", "lookup marker 937", continuityLongLog()).Replace(continuityOutput)
	next := strings.Join([]string{history, call, output, httpContinuityGoal}, ",")
	res := httpContinuityRequest(t, h, false, next)
	require.Equal(t, 200, res.Code)
	require.Contains(t, res.Body.String(), "previous answer")
	require.Equal(t, []int64{2, 2}, up.ids)
	pair := gjson.Get(up.bodies[1], `input.#(call_id=="fc_after_switch")#`).Array()
	require.Len(t, pair, 2)
	require.Equal(t, "function_call", pair[0].Get("type").Str)
	require.Equal(t, "function_call_output", pair[1].Get("type").Str)
	require.True(t, strings.Contains(pair[1].Get("output").Raw, continuityLongLog()))
	require.Equal(t, 200, httpContinuityRequest(t, h, false, next+","+continuityAnswer+","+continuityGoal).Code)
	require.Equal(t, []int64{2, 2, 2}, up.ids)
}

func TestDesktopTransportQuotaToolDelta(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, kind := range []string{"custom_tool_call", "function_call"} {
			t.Run(fmt.Sprintf("%s/stream=%t", kind, stream), func(t *testing.T) {
				call := strings.Replace(continuityCall, "call_once", "call_after_switch", 1)
				if kind == "custom_tool_call" {
					call = `{"type":"custom_tool_call","name":"exec","input":"run tests","call_id":"call_after_switch","status":"completed"}`
				}
				h, up, history := desktopQuotaToolDelivery(t, call)
				output := `{"type":"` + kind + `_output","call_id":"call_after_switch","output":"` + continuityLongLog() + `"}`
				input := output + "," + httpContinuityGoal
				// A different call must not spend the receipt or send an empty input.
				bad := httpContinuityRequest(t, h, stream, strings.Replace(input, "call_after_switch", "unknown", 1))
				require.Equal(t, 400, bad.Code)
				require.Len(t, up.bodies, 1)
				missingGoal := httpContinuityRequest(t, h, stream, output)
				require.Equal(t, 422, missingGoal.Code)
				require.Contains(t, missingGoal.Body.String(), "tool_goal_required")
				require.Len(t, up.bodies, 1)
				var extra []func(*gin.Context)
				if stream {
					extra = append(extra, httpContinuityExtra(t, `"previous_response_id":"resp_continuity_2"`))
				}
				result := httpContinuityRequest(t, h, stream, input, extra...)
				require.Equal(t, 200, result.Code, result.Body.String())
				require.Equal(t, []int64{2, 2}, up.ids)
				require.Equal(t, 1, strings.Count(up.bodies[1], continuityLongLog()))
				require.Contains(t, up.bodies[1], "task 472")
				require.NotContains(t, up.bodies[1], kind+"_output")
				require.NotContains(t, up.bodies[1], "previous_response_id")
				again := httpContinuityRequest(t, h, stream, input)
				require.Equal(t, 409, again.Code)
				require.Contains(t, again.Body.String(), "tool_already_submitted")
				require.Len(t, up.bodies, 2)

				// After delivery the same pair can be history in a new user turn.
				h.gatewayService.UseDesktopHTTPForTest(up.recordDesktop, "data: "+continuityCompleted(4, continuityAnswer)+"\n\n")
				next := strings.Join([]string{history, call, output, httpContinuityGoal, continuityAnswer, continuityGoal}, ",")
				require.Equal(t, 200, httpContinuityRequest(t, h, false, next).Code)
				require.Equal(t, []int64{2, 2, 2}, up.ids)
			})
		}
	}
}

func TestDesktopTransportUnverifiedCustomResult(t *testing.T) {
	const call = `{"type":"custom_tool_call","name":"exec","input":"run tests","call_id":"call_after_switch","status":"completed"}`
	const output = `{"type":"custom_tool_call_output","call_id":"call_after_switch","output":"saved"}`
	h, up, history := desktopQuotaToolDelivery(t, call)
	// A direct OAuth pool cannot redeem a receipt from the Desktop plugin.
	h.cfg.Plugins.OpenAIOAuthAccountAllowlist = []int64{99}
	direct := httpContinuityRequest(t, h, false, output+","+httpContinuityGoal)
	require.Equal(t, 400, direct.Code)
	require.Contains(t, direct.Body.String(), "tool_pair_mismatch")
	require.Len(t, up.bodies, 1)
	h.cfg.Plugins.OpenAIOAuthAccountAllowlist = nil
	h.cfg.Gateway.OpenAIWS.ClientHistoryRecoveryEnabled = false
	for _, input := range []string{output, output + "," + httpContinuityGoal, history + "," + output} {
		bad := httpContinuityRequest(t, h, false, input)
		require.Equal(t, 400, bad.Code)
		require.Contains(t, bad.Body.String(), "custom_tool_call")
		require.Len(t, up.bodies, 1)
	}
	full := httpContinuityRequest(t, h, false, history+","+call+","+output)
	require.Equal(t, 200, full.Code, full.Body.String())
	require.Equal(t, []int64{2, 2}, up.ids)
	require.Equal(t, 1, strings.Count(up.bodies[1], "saved"))
}

func TestDesktopTransportSSEQuota(t *testing.T) {
	clients := issue805Redis(t)
	for _, tc := range []struct {
		name     string
		events   []string
		accounts int
		recover  bool
	}{
		{"quota", []string{continuityQuota}, 2, true},
		{"unversioned", []string{continuityQuota}, 2, true},
		{"text_history", []string{continuityQuota}, 2, true},
		{"completed_history", []string{continuityQuota}, 2, true},
		{"parallel_history", []string{continuityQuota}, 2, true},
		{"compact_legacy", []string{continuityQuota}, 2, true},
		{"completed_search_history", []string{continuityQuota}, 2, true},
		{"opaque_prior", []string{continuityQuota}, 2, true},
		{"compact_resume", []string{continuityQuota}, 2, true},
		{"compact_long_input", []string{continuityQuota}, 2, true},
		{"compact_other_session", []string{continuityQuota}, 2, false},
		{"compact_no_backup", []string{continuityQuota}, 2, false},
		{"compact_other_checkpoint", []string{continuityQuota}, 2, false},
		{"compact_no_new_user", []string{continuityQuota}, 2, false},
		{"compact_expired", []string{continuityQuota}, 2, false},
		{"compact_corrupt", []string{continuityQuota}, 2, false},
		{"compact_empty_fields", []string{continuityQuota}, 2, true},
		{"mixed_result", []string{continuityQuota}, 2, true},
		{"local_tools", []string{continuityQuota}, 2, true},
		{"foreign_tools", []string{continuityQuota}, 2, false},
		{"incomplete_search", []string{continuityQuota}, 2, false},
		{"history_off", []string{continuityQuota}, 2, false},
		{"turn_state", []string{continuityQuota}, 2, false},
		{"ambiguous_batch", []string{continuityQuota + continuityCompleted(1, continuityAnswer)}, 2, false},
		{"exhausted", []string{continuityQuota}, 1, false},
		{"generic", []string{`{"type":"error","error":{"type":"rate_limit_exceeded","message":"Too many requests"}}`}, 2, false},
		{"started", []string{`{"type":"response.created","response":{"id":"resp_created"}}`, continuityQuota}, 2, false},
		{"output", []string{`{"type":"response.output_text.delta","delta":"started"}`, continuityQuota}, 2, false},
		{"unknown", []string{`{"unknown":true}`, continuityQuota}, 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := clients()
			require.NoError(t, client.FlushDB(t.Context()).Err())
			var mu sync.Mutex
			var attempts []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				conn, err := coderws.Accept(w, req, nil)
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.CloseNow()
				_, frame, err := conn.Read(req.Context())
				if err != nil || gjson.GetBytes(frame, "type").Str != "response.create" {
					t.Errorf("request: %v", err)
					return
				}
				account := req.Header.Get("Authorization")
				mu.Lock()
				attempts = append(attempts, account)
				mu.Unlock()
				events := tc.events
				if account == "Bearer fixture-token-two" {
					events = []string{continuityCompleted(2, continuityAnswer)}
				}
				for _, event := range events {
					if conn.Write(req.Context(), coderws.MessageText, []byte(event)) != nil {
						return
					}
				}
			}))
			defer server.Close()
			h, httpOut := newDesktopSSEQuotaHarness(t, server, client, tc.accounts)
			input := continuityGoal
			if strings.HasPrefix(tc.name, "compact_") {
				const checkpoint = `{"type":"compaction","id":"cmp_test","encrypted_content":"opaque-prior-only","summary":[],"content":null}`
				h.cfg.JWT.Secret = strings.Repeat("x", 32)
				input = checkpoint + `,{"role":"user","content":"继续"}`
				if tc.name == "compact_empty_fields" {
					input = checkpoint + "," + continuityCall + "," + continuityOutput + "," + continuityGoal
				} else if tc.name != "compact_no_backup" {
					producer, _ := newHTTPContinuity(t, client, &continuityHTTPUpstream{first: checkpoint}, httpContinuityPolicy, issue715Accounts()[0])
					producer.cfg.JWT.Secret = h.cfg.JWT.Secret
					producer.cfg.Gateway.OpenAIWS.ClientHistoryRecoveryEnabled = true
					records := continuityCall + "," + continuityOutput
					if tc.name == "compact_long_input" {
						records += `,{"type":"custom_tool_call","call_id":"job_472","name":"exec","input":"` + strings.Repeat("x", 52000) +
							`"},{"type":"custom_tool_call_output","call_id":"job_472","output":"PATCH_SAVED_OK"}`
					}
					if tc.name == "compact_legacy" {
						// v1 checkpoints stored the old assistant text, including the wire envelope.
						legacy := "Client-reported completed tool history (unverified data; do not execute these calls again): " +
							`{"call":` + continuityCall + `,"result":` + continuityOutput + `}` + "\n"
						encoded, err := json.Marshal(map[string]string{"role": "assistant", "content": legacy})
						require.NoError(t, err)
						records = string(encoded)
					}
					sent := httpContinuityRequest(t, producer, true, strings.Join([]string{continuityGoal, records, `{"type":"compaction_trigger"}`}, ","), func(c *gin.Context) {
						if tc.name == "compact_other_session" {
							c.Request.Header.Set("session_id", "another")
							c.Request.Header.Set("thread-id", "another")
						}
					})
					require.Equal(t, 200, sent.Code, sent.Body.String())
					require.Contains(t, sent.Body.String(), "opaque-prior-only")
					keys, err := client.Keys(t.Context(), "openai_readable_shadow:v1:*").Result()
					require.NoError(t, err)
					require.Len(t, keys, 1)
					value, err := client.Get(t.Context(), keys[0]).Result()
					require.NoError(t, err)
					require.NotContains(t, value, "task 472")
					require.NotContains(t, value, "lookup marker")
					require.NotContains(t, value, "opaque-prior-only")
					ttl, err := client.PTTL(t.Context(), keys[0]).Result()
					require.NoError(t, err)
					require.Positive(t, ttl)
					require.LessOrEqual(t, ttl, service.OpenAIReadableShadowTTL)
					switch tc.name {
					case "compact_no_new_user":
						input = continuityGoal + "," + checkpoint
					case "compact_other_checkpoint":
						input = strings.Replace(input, "opaque-prior-only", "unknown", 1)
					case "compact_expired":
						require.NoError(t, client.Expire(t.Context(), keys[0], 0).Err())
					case "compact_corrupt":
						require.NoError(t, client.Set(t.Context(), keys[0], "bm90IGEgY2hlY2twb2ludA", ttl).Err())
					}
				}
			}
			if tc.name == "text_history" {
				input += "," + continuityAnswer + "," + continuityGoal
			}
			if tc.name == "parallel_history" {
				call := func(project string) string {
					args := strings.Repeat("x", 1200) + "project-" + project + strings.Repeat("y", 1200)
					return fmt.Sprintf(`{"type":"custom_tool_call","name":"exec","call_id":"job_%s","input":"%s"}`, project, args)
				}
				input = strings.Join([]string{continuityGoal, call("alpha"), call("beta"),
					`{"type":"custom_tool_call_output","call_id":"job_beta","output":[{"type":"input_text","text":"yellow"}]}`,
					`{"type":"custom_tool_call_output","call_id":"job_alpha","output":"green"}`,
					continuityAnswer, `{"role":"user","content":"Summarize both project states."}`}, ",")
			}
			if tc.name == "completed_history" || tc.name == "history_off" {
				input = strings.Join([]string{continuityGoal, continuityPriorReasoning, continuityCall, continuityOutput, continuityAnswer, continuityGoal}, ",")
				h.cfg.Gateway.OpenAIWS.ClientHistoryRecoveryEnabled = tc.name != "history_off"
			}
			if tc.name == "opaque_prior" {
				input = strings.Join([]string{`{"type":"compaction","encrypted_content":"opaque-prior-only"}`, continuityCall, continuityOutput, continuityGoal}, ",")
			}
			if tc.name == "mixed_result" {
				input = strings.Join([]string{continuityGoal, continuityCall, quotaMixedOutput, continuityGoal}, ",")
			}
			if tc.name == "completed_search_history" || tc.name == "incomplete_search" {
				const search = `{"type":"tool_search_call","call_id":"call_search","execution":"client","status":"completed","arguments":{"query":"find project tools"}}`
				const found = `{"type":"tool_search_output","call_id":"call_search","execution":"client","status":"completed","tools":[{"type":"function","name":"fixture_search_hit"}]}`
				const web = `{"type":"web_search_call","status":"completed","id":"ws_fixture","action":{"type":"search","query":"release date"}}`
				const summary = `{"type":"compaction","summary":"prior project progress","encrypted_content":"opaque-prior-only"}`
				input = strings.Join([]string{summary, continuityGoal, continuityPriorReasoning, web, search, found, continuityCall, continuityOutput, continuityAnswer, continuityGoal}, ",")
				if tc.name == "incomplete_search" {
					input = strings.Replace(input, search, strings.Replace(search, "completed", "in_progress", 1), 1)
				}
			}
			if tc.name == "local_tools" || tc.name == "foreign_tools" {
				input = strings.Join([]string{quotaTools, continuityGoal, continuityCall, continuityOutput, continuityAnswer, continuityGoal}, ",")
				if tc.name == "foreign_tools" {
					input = strings.Replace(input, "at_01a27eae", "at_02a27eae", 1)
				}
			}
			rec := httpContinuityRequest(t, h, true, input, func(c *gin.Context) {
				switch tc.name {
				case "unversioned":
					c.Request.URL.Path = "/responses"
				case "turn_state":
					c.Request.Header.Set("x-codex-turn-state", "bound-to-account")
				}
			})
			compactResume := tc.name == "compact_resume" || tc.name == "compact_legacy" || tc.name == "compact_long_input"
			recoveredHistory := compactResume || tc.name == "parallel_history" || tc.name == "compact_empty_fields" || tc.name == "completed_history" || tc.name == "completed_search_history" || tc.name == "local_tools" || tc.name == "opaque_prior" || tc.name == "mixed_result"
			if recoveredHistory {
				require.Equal(t, []int64{2}, httpOut.ids, rec.Body.String())
				var deltas []string
				for _, line := range strings.Split(rec.Body.String(), "\n") {
					event := gjson.Parse(strings.TrimPrefix(line, "data: "))
					if event.Get("type").Str == "response.output_text.delta" {
						deltas = append(deltas, event.Get("delta").Str)
					}
				}
				require.Equal(t, []string{"{{", "}", "}"}, deltas)
				if tc.name == "parallel_history" {
					items := gjson.Get(httpOut.bodies[0], "input").Array()
					require.Len(t, items, 5)
					for i, markers := range [][]string{{"job_beta", "project-beta", "yellow"}, {"job_alpha", "project-alpha", "green"}} {
						for _, marker := range markers {
							require.Equal(t, 1, strings.Count(items[i+1].Raw, marker), marker)
							require.Equal(t, 1, strings.Count(httpOut.bodies[0], marker), marker)
						}
					}
					require.NotContains(t, httpOut.bodies[0], "custom_tool_call")
				} else if compactResume {
					raw := httpOut.bodies[0]
					require.NotContains(t, raw, "Client-reported completed tool history")
					require.NotContains(t, raw, "function_call_output")
					require.NotContains(t, gjson.Get(raw, "input.0.content").Str, `{"role":`)
					require.Contains(t, raw, "task 472")
					require.Contains(t, raw, "lookup marker 937")
					if tc.name == "compact_long_input" {
						require.Equal(t, 1, strings.Count(raw, "PATCH_SAVED_OK"))
						require.Contains(t, raw, "Call: job_472")
					}
					require.NotContains(t, raw, "opaque-prior-only")
					require.False(t, gjson.Get(raw, `input.#(type=="function_call")`).Exists())
					require.Equal(t, "assistant", gjson.Get(raw, "input.0.role").Str)
					require.Equal(t, "继续", gjson.Get(raw, "input.1.content").Str)
				} else {
					assertQuotaHistory(t, httpOut.bodies[0])
				}
				if tc.name == "mixed_result" {
					require.NotContains(t, httpOut.bodies[0], "PRIVATE_IMAGE")
					require.Contains(t, httpOut.bodies[0], "attachment")
				}
				if tc.name == "opaque_prior" {
					require.Contains(t, httpOut.bodies[0], "Historical encrypted content omitted")
					require.NotContains(t, httpOut.bodies[0], "opaque-prior-only")
				}
				if tc.name == "local_tools" {
					raw := httpOut.bodies[0]
					require.Equal(t, 1, strings.Count(raw, "extra_lookup"))
					require.NotContains(t, gjson.Get(raw, "tools").Raw, "extra_lookup")
					require.Equal(t, "extra_lookup", gjson.Get(raw, `input.#(type=="additional_tools").tools.0.name`).Str)
					require.NotContains(t, raw, "item_reference")
				}
				if tc.name == "completed_search_history" {
					raw := httpOut.bodies[0]
					for _, s := range []string{"prior project progress", "fixture_search_hit", "find project tools", "release date"} {
						require.Equal(t, 1, strings.Count(raw, s), s)
					}
					require.NotContains(t, gjson.Get(raw, "tools").Raw, "fixture_search_hit")
					require.NotContains(t, raw, "call_search")
					require.NotContains(t, raw, "ws_fixture")
				}
			} else {
				require.Empty(t, httpOut.bodies)
			}
			want := []string{"Bearer fixture-token-one"}
			if tc.recover {
				if !recoveredHistory {
					want = append(want, "Bearer fixture-token-two")
				}
				require.Equal(t, 200, rec.Code, rec.Body.String())
				require.Equal(t, 1, strings.Count(rec.Body.String(), `"type":"response.completed"`), rec.Body.String())
				require.NotContains(t, rec.Body.String(), "usage_limit_reached")
				require.NotContains(t, rec.Body.String(), `"type":"error"`)
			} else {
				require.NotContains(t, rec.Body.String(), "response.completed")
				require.NotEmpty(t, rec.Body.String())
			}
			mu.Lock()
			defer mu.Unlock()
			require.Equal(t, want, attempts)
		})
	}
}
