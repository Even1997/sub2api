//go:build unit

package handler

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIOwnerCooldownHTTP(t *testing.T) {
	clients := issue805Redis(t)
	const task = "Read the project status and report the build number for 472."
	agent := strings.Replace(issue715Agent, "Task: update ledger\\nPayload:\\n", task, 1)
	for _, name := range []string{
		"dispatch", "agent_only", "parent", "alias", "child", "child_overload", "child_tool", "child_metadata", "older_prefix", "paired", "tool", "tool_pointer", "overload",
		"no_backup", "opaque", "incomplete_tool", "unknown_dispatch", "switch_budget", "disabled", "lost_reply", "tampered_call",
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
			} else if name == "paired" || name == "tampered_call" {
				firstOutput += "," + continuityCall
			}
			upstream := &continuityHTTPUpstream{first: firstOutput}
			first, _ := newHTTPContinuity(t, client, upstream, httpContinuityPolicy, accounts[0])
			first.cfg.Gateway.OpenAIAgentDispatchMode = "enforce"
			result := httpContinuityRequest(t, first, true, continuityGoal)
			require.Equal(t, http.StatusOK, result.Code, result.Body.String())
			require.Equal(t, []int64{1}, upstream.ids)
			owners := issue805Owners(t, client)
			if !tool {
				require.Len(t, owners, 1)
			}
			var opts []func(*gin.Context)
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
			if name == "overload" || name == "child_overload" {
				accounts[0].RateLimitResetAt, accounts[0].OverloadUntil = nil, &until
			}
			if name == "no_backup" {
				accounts = accounts[:1]
			}
			next, _ := newHTTPContinuity(t, clients(), upstream, httpContinuityPolicy, accounts...)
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
			if name == "overload" || name == "child_overload" {
				require.Equal(t, until, *accounts[0].OverloadUntil)
			} else {
				require.Equal(t, until, *accounts[0].RateLimitResetAt)
			}
			switch name {
			case "lost_reply":
				require.GreaterOrEqual(t, reply.Code, 400)
				require.Equal(t, []int64{1, 2}, upstream.ids)
				return
			case "tampered_call":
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
