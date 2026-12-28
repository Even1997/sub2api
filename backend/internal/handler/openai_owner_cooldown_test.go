//go:build unit

package handler

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/securityaudit"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

func TestOpenAIOwnerCooldownHTTP(t *testing.T) {
	clients := issue805Redis(t)
	const task = "Read the project status and report the build number for 472."
	agent := strings.Replace(issue715Agent, "Task: update ledger\\nPayload:\\n", task, 1)
	for _, name := range []string{
		"dispatch", "agent_only", "parent", "alias", "child", "child_overload", "child_tool", "child_metadata", "older_prefix", "paired", "tool", "tool_pointer", "overload",
		"no_backup", "opaque", "incomplete_tool", "unknown_dispatch", "switch_budget", "disabled", "lost_reply", "tampered_call",
		"auto_pause", "manual_pause", "route_changed", "expired_proof", "failed_proof", "expired_then_tampered", "http_recovery_off",
	} {
		t.Run(name, func(t *testing.T) {
			client := clients()
			require.NoError(t, client.FlushDB(t.Context()).Err())
			accounts := issue715Accounts()
			firstOutput := agent
			if name == "opaque" {
				firstOutput = strings.Replace(agent, task, "continue", 1)
			}
			tool := name == "tool" || name == "tool_pointer" || name == "child_tool"
			if tool {
				firstOutput = continuityCall
			} else if name == "expired_then_tampered" {
				calls, _ := continuityBatch(2)
				firstOutput += "," + calls
			} else if name == "paired" || name == "tampered_call" || name == "expired_proof" || name == "failed_proof" || name == "http_recovery_off" {
				firstOutput += "," + continuityCall
			}
			upstream := &continuityHTTPUpstream{first: firstOutput}
			first, _ := newHTTPContinuity(t, client, upstream, httpContinuityPolicy, accounts[0])
			first.cfg.Gateway.OpenAIAgentDispatchMode = "enforce"
			var opts []func(*gin.Context)
			if name == "expired_proof" || name == "auto_pause" {
				opts = append(opts, func(c *gin.Context) { c.Request.URL.Path = "/responses" })
			}
			result := httpContinuityRequest(t, first, true, continuityGoal, opts...)
			require.Equal(t, http.StatusOK, result.Code, result.Body.String())
			require.Equal(t, []int64{1}, upstream.ids)
			owners := issue805Owners(t, client)
			if !tool {
				require.Len(t, owners, 1)
			}
			if strings.HasPrefix(name, "child") {
				const parent = "separate-parent"
				key := "openai:" + service.DeriveSessionHashFromSeed(parent)
				cache := repository.NewGatewayCache(client)
				require.NoError(t, cache.SetSessionAccountID(t.Context(), 3132, key, accounts[1].ID, time.Hour))
				opts = append(opts, func(c *gin.Context) {
					c.Request.Header.Set("x-openai-subagent", "worker")
					c.Request.Header.Set("x-codex-parent-thread-id", parent)
				})
				t.Cleanup(func() {
					id, err := cache.GetSessionAccountID(context.Background(), 3132, key)
					require.NoError(t, err)
					require.Equal(t, int64(2), id)
				})
			}
			until := time.Now().Add(3 * time.Hour)
			accounts[0].RateLimitResetAt = &until
			switch name {
			case "auto_pause":
				accounts[0].RateLimitResetAt = nil
				accounts[0].Extra = map[string]any{"auto_pause_5h_threshold": 0.9, "codex_5h_used_percent": 96.0,
					"codex_5h_reset_at": until.Format(time.RFC3339), "codex_usage_updated_at": time.Now().Format(time.RFC3339)}
			case "manual_pause":
				accounts[0].Schedulable = false
			case "route_changed":
				accounts[0].Credentials = map[string]any{"access_token": "changed-identity", "base_url": "https://changed.example"}
			}
			if name == "overload" || name == "child_overload" {
				accounts[0].RateLimitResetAt, accounts[0].OverloadUntil = nil, &until
			}
			if name == "no_backup" {
				accounts = accounts[:1]
			}
			policy := httpContinuityPolicy
			if name == "http_recovery_off" {
				policy = "{}"
			}
			next, _ := newHTTPContinuity(t, clients(), upstream, policy, accounts...)
			if name == "disabled" {
				settings := service.NewSettingService(&omit409SettingsRepo{enabled: false}, &config.Config{})
				next = newOpenAIResponsesFailoverTestHandlerWithSettingsAndCache(t, upstream, repository.NewGatewayCache(clients()), settings, accounts...)
			}
			next.cfg.Gateway.OpenAIAgentDispatchMode = "enforce"
			input := continuityGoal + "," + firstOutput
			switch name {
			case "child_metadata":
				input = strings.TrimSuffix(input, "}") + `,"internal_chat_message_metadata_passthrough":{"fixture":true}}`
			case "agent_only":
				input = agent
			case "switch_budget":
				next.maxAccountSwitches = 0
			case "lost_reply":
				upstream.reply = func(int) (*http.Response, error) { return nil, io.ErrUnexpectedEOF }
			case "tampered_call":
				input = strings.Replace(input, "9007199254740993", "1111", 1) + "," + continuityOutput
			case "unknown_dispatch":
				input += "," + strings.Replace(agent, "fixture-task-reference-715", "unknown-task", 1)
			case "expired_proof", "failed_proof", "expired_then_tampered", "http_recovery_off":
				keys := client.Keys(t.Context(), "openai_tool_provenance:v1:*").Val()
				require.NotEmpty(t, keys)
				if name == "failed_proof" {
					require.NoError(t, client.Set(t.Context(), keys[0], "failed", time.Minute).Err())
				} else {
					require.NoError(t, client.Del(t.Context(), keys[0]).Err())
				}
				if name == "expired_then_tampered" {
					_, results := continuityBatch(2)
					input = strings.ReplaceAll(input, "9007199254740993", "42") + "," + results
				} else {
					input += "," + continuityOutput
				}
			case "paired":
				input += "," + continuityOutput
			case "alias":
				opts = append(opts, func(c *gin.Context) {
					c.Request.Header.Set("x-openai-subagent", "worker")
					c.Request.Header.Set("x-codex-parent-thread-id", "continuity-http")
				})
			case "parent":
				opts = append(opts, func(c *gin.Context) {
					c.Request.Header.Set("session_id", "worker")
					c.Request.Header.Set("thread-id", "worker")
					c.Request.Header.Set("x-openai-subagent", "worker")
					c.Request.Header.Set("x-codex-parent-thread-id", "continuity-http")
				})
			case "older_prefix":
				older := strings.NewReplacer("fixture-task-reference-715", "old-task", task, "Check the earlier build.").Replace(agent)
				input = older + "," + input
			case "incomplete_tool":
				input += "," + continuityCall
			case "tool", "tool_pointer", "child_tool":
				input = continuityOutput + "," + httpContinuityGoal
				if name == "tool_pointer" {
					opts = append(opts, httpContinuityExtra(t, `"previous_response_id":"resp_http_1"`))
				}
			}
			reply := httpContinuityRequest(t, next, true, input, opts...)
			require.Equal(t, owners, issue805Owners(t, client))
			if name == "auto_pause" {
				require.Nil(t, accounts[0].RateLimitResetAt)
			} else if name == "overload" || name == "child_overload" {
				require.Equal(t, until, *accounts[0].OverloadUntil)
			} else {
				require.Equal(t, until, *accounts[0].RateLimitResetAt)
			}
			switch name {
			case "lost_reply":
				require.GreaterOrEqual(t, reply.Code, 400)
				require.Equal(t, []int64{1, 2}, upstream.ids)
				return
			case "tampered_call", "manual_pause", "route_changed", "failed_proof", "expired_then_tampered", "http_recovery_off":
				require.Equal(t, http.StatusConflict, reply.Code)
				require.Equal(t, []int64{1}, upstream.ids)
				return
			case "no_backup", "opaque", "incomplete_tool", "unknown_dispatch", "switch_budget", "disabled", "alias":
				require.Equal(t, http.StatusTooManyRequests, reply.Code, reply.Body.String())
				require.NotEmpty(t, reply.Header().Get("Retry-After"))
				require.Equal(t, []int64{1}, upstream.ids)
				return
			}
			require.Equal(t, http.StatusOK, reply.Code, reply.Body.String())
			require.Contains(t, reply.Body.String(), "continued")
			require.Equal(t, []int64{1, 2}, upstream.ids)
			wire := upstream.bodies[1]
			if name == "expired_proof" {
				require.Contains(t, wire, "unverified data")
				require.Equal(t, 1, strings.Count(wire, "lookup marker 937"))
				require.Equal(t, 1, strings.Count(wire, "9007199254740993"))
				require.False(t, gjson.Get(wire, `input.#(type=="function_call")`).Exists())
				require.False(t, gjson.Get(wire, `input.#(type=="function_call_output")`).Exists())
				require.Empty(t, client.Keys(t.Context(), "openai_tool_provenance:v1:*").Val())
			}
			require.NotContains(t, wire, "previous_response_id")
			require.NotContains(t, wire, "fixture-task-reference-715")
			require.NotContains(t, wire, "internal_chat_message_metadata_passthrough")
			require.NotContains(t, wire, "old-task")
			if name == "older_prefix" {
				require.Equal(t, 1, strings.Count(wire, "Check the earlier build."))
			}
			if name != "agent_only" {
				require.Contains(t, wire, "task 472")
			}
			if name == "paired" {
				require.Equal(t, 1, strings.Count(wire, "lookup marker 937"))
				require.Equal(t, 1, strings.Count(wire, "9007199254740993"))
			}
			if tool {
				require.Equal(t, 1, strings.Count(wire, "lookup marker 937"))
				require.False(t, gjson.Get(wire, `input.#(type=="function_call_output")`).Exists())
				again := httpContinuityRequest(t, next, true, input, opts...)
				require.Equal(t, http.StatusConflict, again.Code, again.Body.String())
				require.Contains(t, again.Body.String(), "tool_already_submitted")
				require.Len(t, upstream.ids, 2)
			} else {
				dispatch := gjson.Get(wire, `input.#(type=="agent_message")`)
				require.Equal(t, "/root", dispatch.Get("author").Str, wire)
				require.Equal(t, "/root/worker", dispatch.Get("recipient").Str)
				require.Equal(t, task, dispatch.Get("content.0.text").Str)
				require.Equal(t, 1, strings.Count(wire, task))
			}
		})
	}
}

// A principal can have several live Codex threads. A different thread's
// calls must not overwrite the delivery evidence of an active assignment.
func TestOpenAIOwnerCooldownLongSession(t *testing.T) {
	clients := issue805Redis(t)
	client := clients()
	accounts := issue715Accounts()
	calls, results := continuityBatch(50)
	more, outputs := continuityBatch(45)
	more = strings.ReplaceAll(more, "call_batch_", "call_more_")
	outputs = strings.ReplaceAll(outputs, "call_batch_", "call_more_")
	agent := strings.Replace(issue715Agent, "Task: update ledger\\nPayload:\\n", "Check the project status for task 472.", 1)
	history := strings.Join([]string{continuityGoal, agent, calls, results}, ",")
	up := &continuityHTTPUpstream{reply: func(n int) (*http.Response, error) {
		if n == 1 {
			return continuityHTTPCompleted(n, agent+","+calls), nil
		}
		if n == 2 {
			return continuityHTTPCompleted(n, more), nil
		}
		return continuityHTTPCompleted(n, continuityAnswer), nil
	}}
	seed, _ := newHTTPContinuity(t, client, up, httpContinuityPolicy, accounts[0])
	seed.cfg.Gateway.OpenAIAgentDispatchMode = "enforce"
	for _, input := range []string{continuityGoal, history} {
		reply := httpContinuityRequest(t, seed, true, input)
		require.Equal(t, 200, reply.Code, reply.Body.String())
	}
	original := client.Keys(t.Context(), "openai_tool_provenance:v1:*").Val()
	require.Len(t, original, 95)
	for i := range 10 {
		peer := &continuityHTTPUpstream{first: agent + "," + calls}
		worker, _ := newHTTPContinuity(t, clients(), peer, httpContinuityPolicy, accounts[0])
		worker.cfg.Gateway.OpenAIAgentDispatchMode = "enforce"
		reply := httpContinuityRequest(t, worker, true, continuityGoal, func(c *gin.Context) {
			c.Request.Header.Set("session_id", fmt.Sprintf("worker-%d", i))
			c.Request.Header.Set("thread-id", fmt.Sprintf("worker-%d", i))
		})
		require.Equal(t, 200, reply.Code, reply.Body.String())
	}
	until := time.Now().Add(3 * time.Hour)
	accounts[0].RateLimitResetAt = &until
	next, _ := newHTTPContinuity(t, clients(), up, httpContinuityPolicy, accounts...)
	next.cfg.Gateway.OpenAIAgentDispatchMode = "enforce"
	reply := httpContinuityRequest(t, next, true, history+","+more+","+outputs)
	require.Equal(t, 200, reply.Code, reply.Body.String())
	require.Equal(t, []int64{1, 1, 2}, up.ids)
	require.Equal(t, 95, strings.Count(up.bodies[2], "lookup marker 937"))
	require.NotContains(t, up.bodies[2], "fixture-task-reference-715")
	require.EqualValues(t, 95, client.Exists(t.Context(), original...).Val())
	for _, pattern := range []string{"openai_tool_provenance:v1:*", "openai_agent_shadow_epoch:v1:*", "openai_agent_owner:v1:*"} {
		keys := client.Keys(t.Context(), pattern).Val()
		require.NotEmpty(t, keys)
		for _, key := range keys {
			require.Greater(t, client.PTTL(t.Context(), key).Val(), 23*time.Hour, pattern)
		}
	}
}

func TestOpenAIOwnerCooldownHistory(t *testing.T) {
	clients := issue805Redis(t)
	for _, mode := range []string{"failed", "conflict", "quota", "tampered_result", "tampered_call", "reordered", "latest_failed", "missing_later", "legacy", "disabled", "audit", "late_change"} {
		t.Run(mode, func(t *testing.T) {
			client := clients()
			ctx := t.Context()
			require.NoError(t, client.FlushDB(ctx).Err())
			accounts := issue715Accounts()
			const task = "Check the project status for task 472."
			agent := strings.Replace(issue715Agent, "Task: update ledger\\nPayload:\\n", task, 1)
			calls, results := continuityBatch(50)
			// Match both production history sizes, spanning multiple Redis reads.
			total := 94
			if mode == "conflict" {
				total = 255
			}
			more, outputs := continuityBatch(44)
			more = strings.ReplaceAll(more, "call_batch_", "call_more_")
			outputs = strings.ReplaceAll(outputs, "call_batch_", "call_more_")
			history := strings.Join([]string{continuityGoal, agent, calls, results}, ",")
			var extraCalls, extraResults []string
			for left := total - 94; left > 0; left -= 54 {
				c, o := continuityBatch(min(54, left))
				prefix := fmt.Sprintf("call_extra_%d_", left)
				extraCalls = append(extraCalls, strings.ReplaceAll(c, "call_batch_", prefix))
				extraResults = append(extraResults, strings.ReplaceAll(o, "call_batch_", prefix))
			}
			up := &continuityHTTPUpstream{reply: func(n int) (*http.Response, error) {
				if n == 1 {
					return continuityHTTPCompleted(n, agent+","+calls), nil
				}
				if n <= 1+len(extraCalls) {
					return continuityHTTPCompleted(n, extraCalls[n-2]), nil
				}
				switch n - len(extraCalls) {
				case 2:
					return continuityHTTPCompleted(n, more), nil
				case 3:
					if mode == "quota" {
						return &http.Response{StatusCode: 429, Header: http.Header{"Content-Type": {"application/json"}},
							Body: io.NopCloser(strings.NewReader(`{"error":{"type":"usage_limit_reached","message":"The usage limit has been reached","resets_in_seconds":666}}`))}, nil
					}
				}
				return continuityHTTPCompleted(n, continuityAnswer), nil
			}}
			seed, _ := newHTTPContinuity(t, client, up, httpContinuityPolicy, accounts[0])
			seed.cfg.Gateway.OpenAIAgentDispatchMode = "enforce"
			const pattern = "openai_tool_provenance:v1:*"
			require.Equal(t, 200, httpContinuityRequest(t, seed, true, continuityGoal).Code)
			old := client.Keys(ctx, pattern).Val()
			require.Len(t, old, 50)
			for i, batch := range extraCalls {
				require.Equal(t, 200, httpContinuityRequest(t, seed, true, history).Code)
				history += "," + batch + "," + extraResults[i]
			}
			require.Equal(t, 200, httpContinuityRequest(t, seed, true, history).Code)
			state := "conflict"
			if mode == "failed" {
				state = "failed"
			}
			require.NoError(t, client.Set(ctx, old[0], state, time.Minute).Err())
			input := strings.Join([]string{history, more, outputs}, ",")
			policy := httpContinuityPolicy
			switch mode {
			case "tampered_result":
				input = strings.Replace(input, "lookup marker 937", "changed marker", 1)
			case "tampered_call":
				input = strings.ReplaceAll(input, "9007199254740993", "42")
			case "reordered":
				input = strings.Join([]string{continuityGoal, agent, calls, more, results, outputs}, ",")
			case "disabled":
				policy = "{}"
			case "latest_failed", "missing_later", "legacy":
				keys := client.Keys(ctx, pattern).Val()
				require.Len(t, keys, 94)
				for _, key := range keys {
					if slices.Contains(old, key) {
						continue
					}
					switch mode {
					case "latest_failed":
						require.NoError(t, client.Set(ctx, key, "failed", time.Minute).Err())
					case "missing_later":
						require.NoError(t, client.Del(ctx, key).Err())
					case "legacy":
						raw, err := sjson.Delete(client.Get(ctx, key).Val(), "prior_input")
						require.NoError(t, err)
						require.NoError(t, client.Set(ctx, key, raw, time.Minute).Err())
					}
				}
			}
			if mode != "quota" {
				until := time.Now().Add(time.Hour)
				accounts[0].RateLimitResetAt = &until
			}
			next, _ := newHTTPContinuity(t, clients(), up, policy, accounts...)
			next.cfg.Gateway.OpenAIAgentDispatchMode = "enforce"
			seen := 0
			if mode == "quota" || mode == "audit" || mode == "late_change" {
				audit := &httpContinuityAudit{recoveredWSAuditPrompt: &recoveredWSAuditPrompt{}, block: mode == "audit", inspect: func(ctx context.Context, req securityaudit.Request) {
					seen++
					require.True(t, req.NoBodyRetention && service.HasRecoveredContextPrivacy(ctx))
					if mode == "late_change" {
						state = "failed"
						require.NoError(t, client.Set(ctx, old[0], state, time.Minute).Err())
					}
				}}
				next.contentModerationService = continuityModeration()
				next.securityAuditCoordinator = securityaudit.NewCoordinator(securityaudit.NewLegacyModerationAdapter(next.contentModerationService), audit)
			}
			reply := httpContinuityRequest(t, next, true, input)
			if mode == "quota" || mode == "audit" || mode == "late_change" {
				require.Equal(t, 1, seen)
			}
			require.Equal(t, state, client.Get(ctx, old[0]).Val())
			if mode == "audit" {
				require.Contains(t, reply.Body.String(), "prompt_guard_blocked")
				require.Equal(t, []int64{1, 1}, up.ids)
				return
			}
			if mode != "failed" && mode != "conflict" && mode != "quota" {
				require.Equal(t, http.StatusConflict, reply.Code, reply.Body.String())
				require.Equal(t, []int64{1, 1}, up.ids)
				return
			}
			require.Equal(t, 200, reply.Code, reply.Body.String())
			want := []int64{1, 1}
			for range extraCalls {
				want = append(want, 1)
			}
			if mode == "quota" {
				want = append(want, 1)
			}
			require.Equal(t, append(want, 2), up.ids)
			wire := up.bodies[len(up.bodies)-1]
			require.Equal(t, total, strings.Count(wire, "unverified data"))
			require.Equal(t, total, strings.Count(wire, "lookup marker 937"))
			require.Equal(t, 1, strings.Count(wire, task))
			require.NotContains(t, wire, "fixture-task-reference-715")
			for _, item := range gjson.Get(wire, "input").Array() {
				require.NotContains(t, item.Get("type").Str, "call")
			}
		})
	}
}

func TestOpenAIOwnerCooldownExplicitQuota(t *testing.T) {
	clients := issue805Redis(t)
	for _, mode := range []string{"switch", "transient", "no_budget", "no_backup", "tampered", "unconfirmed", "server_error", "double_quota"} {
		t.Run(mode, func(t *testing.T) {
			client := clients()
			require.NoError(t, client.FlushDB(t.Context()).Err())
			accounts := issue715Accounts()
			if mode == "double_quota" {
				third := accounts[1]
				third.ID, third.Priority = 3, 2
				accounts = append(accounts, third)
			}
			task := strings.Replace(issue715Agent, "Task: update ledger\\nPayload:\\n", "Look up status of task 472 and report back.", 1)
			up := &continuityHTTPUpstream{reply: func(n int) (*http.Response, error) {
				switch n {
				case 1:
					return continuityHTTPCompleted(n, task+","+continuityCall), nil
				case 2, 3:
					if n == 3 && mode != "double_quota" {
						return continuityHTTPCompleted(n, continuityAnswer), nil
					}
					status, payload := 429, `{"error":{"type":"usage_limit_reached","message":"The usage limit has been reached","resets_in_seconds":666}}`
					switch mode {
					case "transient":
						payload = `{"error":{"type":"rate_limit_error","message":"slow down"}}`
					case "unconfirmed":
						return nil, io.ErrUnexpectedEOF
					case "server_error":
						status = 503
					}
					return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
						Body: io.NopCloser(strings.NewReader(payload))}, nil
				default:
					return continuityHTTPCompleted(n, continuityAnswer), nil
				}
			}}
			seed, _ := newHTTPContinuity(t, clients(), up, httpContinuityPolicy, accounts[0])
			seed.cfg.Gateway.OpenAIAgentDispatchMode = "enforce"
			path := func(c *gin.Context) { c.Request.URL.Path = "/responses" }
			require.Equal(t, 200, httpContinuityRequest(t, seed, true, continuityGoal, path).Code)
			if mode == "no_backup" {
				accounts = accounts[:1]
			}
			next, _ := newHTTPContinuity(t, clients(), up, httpContinuityPolicy, accounts...)
			next.cfg.Gateway.OpenAIAgentDispatchMode = "enforce"
			if mode == "no_budget" {
				next.maxAccountSwitches = 0
			}
			input := strings.Join([]string{continuityGoal, task, continuityCall, continuityOutput}, ",")
			if mode == "tampered" {
				input = strings.Replace(input, "9007199254740993", "42", 1)
			}
			reply := httpContinuityRequest(t, next, true, input, path)
			if mode != "switch" && mode != "double_quota" {
				require.GreaterOrEqual(t, reply.Code, 400, reply.Body.String())
				require.Equal(t, []int64{1, 1}, up.ids)
				return
			}
			require.Equal(t, 200, reply.Code, reply.Body.String())
			want := []int64{1, 1, 2}
			if mode == "double_quota" {
				want = append(want, 3)
			}
			require.Equal(t, want, up.ids)
			for _, sent := range up.bodies[2:] {
				require.Equal(t, 1, strings.Count(sent, "lookup marker 937"))
				require.NotContains(t, sent, "fixture-task-reference-715")
			}
		})
	}
}

func TestOpenAIOwnerCooldownFullProofIndex(t *testing.T) {
	client := issue805Redis(t)()
	cache := repository.NewGatewayCache(client).(service.OpenAIToolProvenanceCache)
	ctx := t.Context()
	const ttl = service.OpenAIDispatchProofTTL
	scope := func(i int) string { return fmt.Sprintf("%064x:%064x", 1, i) }
	limit := service.OpenAIProofRecordLimit(ttl)
	for i := range limit {
		require.NoError(t, cache.ReserveOpenAIToolProvenance(ctx, scope(i), "pending:old", ttl))
		require.NoError(t, cache.FinishOpenAIToolProvenance(ctx, scope(i), "pending:old", "old", true, ttl))
	}
	for i := range 3 {
		require.NoError(t, cache.ReserveOpenAIToolProvenance(ctx, scope(limit+i), "pending:new", ttl))
	}
	for i := range 3 {
		key := scope(limit + i)
		require.NoError(t, cache.FinishOpenAIToolProvenance(ctx, key, "pending:new", "new", true, ttl))
		value, err := cache.GetOpenAIToolProvenance(ctx, key)
		require.NoError(t, err)
		require.Equal(t, "new", value)
	}
	require.Len(t, client.Keys(ctx, "openai_tool_provenance:v1:*").Val(), limit)
}

func TestOpenAIOwnerCooldownWSDispatch(t *testing.T) {
	clients := issue805Redis(t)
	checks := continuityChecks{enforceDispatch: true, desktop: true}
	first := newContinuitySocketWithChecks(t, clients(), continuityBoth, func(n int) []string {
		return []string{continuityCompleted(n, issue715Agent)}
	}, checks)
	require.Equal(t, "completed", first.send(t, continuityFrame(continuityGoal, "", "A", "Look up status")))
	_ = first.clientConn.CloseNow()
	checks.rejectFirstAccount = true
	next := newContinuitySocketWithChecks(t, clients(), continuityBoth, func(n int) []string {
		return []string{continuityCompleted(n+1, continuityAnswer)}
	}, checks)
	require.NoError(t, next.accounts.SetRateLimited(t.Context(), next.accounts.accounts[0].ID, time.Now().Add(time.Hour)))
	require.Equal(t, "completed", next.send(t, continuityFrame(continuityGoal+","+issue715Agent, "", "B", "Look up status")))
	frames := next.received()
	require.Len(t, frames, 1)
	require.Contains(t, frames[0], "update ledger")
	require.NotContains(t, frames[0], "fixture-task-reference-715")
	require.Equal(t, "/root/worker", gjson.Get(frames[0], `input.#(type=="agent_message").recipient`).Str)
	require.Zero(t, next.refusals)
}

func TestOpenAIOwnerCooldownWSReconnect(t *testing.T) {
	clients := issue805Redis(t)
	first := newContinuitySocket(t, clients(), continuityBoth, func(n int) []string {
		return []string{continuityCompleted(n, continuityCall)}
	})
	require.Equal(t, "completed", first.send(t, continuityFrame(continuityGoal, "", "A", "Look up status")))
	_ = first.clientConn.CloseNow()
	frame := continuityFrame(continuityOutput, "resp_continuity_1", "B", "Summarize the project status")
	for i := 0; i < 2; i++ {
		next := newContinuitySocketWithChecks(t, clients(), continuityBoth, func(n int) []string {
			return []string{continuityCompleted(n+1, continuityAnswer)}
		}, continuityChecks{rejectFirstAccount: true})
		require.NoError(t, next.accounts.SetRateLimited(t.Context(), next.accounts.accounts[0].ID, time.Now().Add(time.Hour)))
		got := next.send(t, frame)
		if i == 1 {
			require.NotEqual(t, "completed", got)
			require.Empty(t, next.received())
			return
		}
		require.Equal(t, "completed", got)
		frames := next.received()
		require.Len(t, frames, 1)
		require.Equal(t, 1, strings.Count(frames[0], "lookup marker 937"))
		require.Equal(t, 1, strings.Count(frames[0], "9007199254740993"))
		require.NotContains(t, frames[0], "previous_response_id")
		require.Zero(t, next.refusals)
	}
}
