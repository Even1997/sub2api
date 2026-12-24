//go:build unit

package handler

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type dispatchProbeHTTP struct {
	service.HTTPUpstream
	sent []string
	seed bool
}

func (u *dispatchProbeHTTP) Do(r *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	b, e := io.ReadAll(r.Body)
	if e != nil {
		return nil, e
	}
	u.sent = append(u.sent, string(b))
	out := `[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"provider-reached"}]}]`
	if len(u.sent) == 1 && u.seed {
		out = "[" + issue715Agent + "]"
	}
	event := fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_local_offline_%d","status":"completed","model":%q,"output":%s,"usage":{"input_tokens":5,"output_tokens":3}}}`, len(u.sent), gjson.GetBytes(b, "model").String(), out)
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("event: response.completed\ndata: " + event + "\n\n"))}, nil
}

func TestAgentDispatchNativeHTTP(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const old = `{"type":"message","role":"user","content":"ancestor: 731"}`
	const fresh = `{"type":"message","role":"user","content":"A new independent user task"}`
	const tools = `{"type":"function_call","name":"read","call_id":"call_test","arguments":"{}"},{"type":"function_call_output","call_id":"call_test","output":"fixture-previous-result"}`
	const trailing = `{"role":"developer","content":"Just a policy, not a task."}`
	const blank = `{"role":"user","content":"   "}`
	const oldReason = `{"type":"reasoning","summary":[{"type":"summary_text","text":"earlier note"}],"encrypted_content":"mock-opaque-r"}`
	const summary = `{"type":"compaction_summary","summary":"summary of inherited context","encrypted_content":"mock-compaction"}`
	opaque := issue715Agent
	text := strings.Replace(opaque, `"type":"encrypted_content","encrypted_content":"fixture-task-reference-715"`, `"type":"input_text","text":"new-clear-xyz"`, 1)
	other := strings.Replace(opaque, "fixture-task-reference-715", "other-fixture-task", 1)
	top := `{"type":"agent_message","author":"/root","recipient":"/root/worker","encrypted_content":"fixture-task-reference-715","content":[{"type":"input_text","text":"Task label only"}]}`
	for _, m := range []string{"gpt-6.1-sol", "gpt-6.2-sol", "gpt-6.2-astra", "gpt-6.3-astra"} {
		for _, tc := range []struct {
			name, items string
			seed, same  bool
		}{
			{"fork_headers", old + "," + opaque, true, false},
			{"same_headers", old + "," + opaque, true, true},
			{"no_history_only_instructions", opaque, false, false},
			{"trailing_tools", old + "," + opaque + "," + tools, false, false},
			{"trailing_developer", old + "," + opaque + "," + trailing, false, false},
			{"trailing_reason", old + "," + opaque + "," + oldReason, false, false},
			{"trailing_blank", old + "," + opaque + "," + blank, false, false},
			{"top_with_suffix", old + "," + top + "," + trailing, false, false},
			{"old_then_fresh", opaque + "," + fresh, false, false},
			{"old_then_clear", other + "," + old + "," + text, false, false},
			{"clear_alone", old + "," + text, false, false},
			{"many_new_agents", old + "," + other + "," + opaque, false, false},
			{"two_agent_first_known", old + "," + opaque + "," + other, true, true},
			{"two_agent_last_known", old + "," + other + "," + opaque, true, true},
			{"summary_and_fresh", summary + "," + fresh, false, false},
			{"agent_after_summary", summary + "," + old + "," + opaque, false, false},
			{"summary_then_clear", summary + "," + old + "," + text, false, false},
			{"plain_history", old + "," + fresh, false, false},
			{"old_then_opaque", other + "," + old + "," + opaque, false, false},
			{"bare", opaque, false, false},
			{"no_instructions", old + "," + opaque, false, false},
			{"two_and_blank", other + "," + opaque + "," + blank, false, false},
			{"change_model", old + "," + opaque, true, true},
			{"nonstream", old + "," + opaque, false, false},
			{"duplicate", old + "," + opaque + "," + opaque, false, false},
			{"continue", old + "," + opaque + "," + `{"role":"user","content":"继续"}`, false, false},
		} {
			t.Run(m+"/"+tc.name, func(t *testing.T) {
				settings := service.NewSettingService(&omit409SettingsRepo{enabled: true}, &config.Config{})
				sink := &dispatchProbeHTTP{seed: tc.seed}
				h := newOpenAIResponsesFailoverTestHandlerWithSettingsAndCache(t, sink, nil, settings, issue715Accounts()[1])
				h.cfg.Gateway.OpenAIAgentDispatchMode = "enforce"
				send := func(input string, isChild bool) (int, string) {
					raw := fmt.Sprintf(`{"model":%q,"instructions":"Read the next assignment carefully.","stream":true,"store":false,"input":[%s]}`, m, input)
					if tc.name == "no_instructions" || tc.name == "bare" {
						raw = strings.Replace(raw, `"instructions":"Read the next assignment carefully.",`, "", 1)
					}
					if tc.name == "nonstream" {
						raw = strings.Replace(raw, `"stream":true`, `"stream":false`, 1)
					}
					if tc.name == "change_model" && !isChild {
						parentModel := "gpt-6.1-sol"
						if parentModel == m {
							parentModel = "gpt-6.2-astra"
						}
						raw = strings.Replace(raw, m, parentModel, 1)
					}
					c, rec := newIssue715Context(t, raw)
					c.Request.Header.Set("session_id", "fixture-parent")
					if isChild {
						if !tc.same {
							c.Request.Header.Set("session_id", "fixture-child")
						}
						c.Request.Header.Set("x-openai-subagent", "worker")
						c.Request.Header.Set("x-codex-parent-thread-id", "fixture-parent")
						c.Request.Header.Set("x-codex-turn-metadata", `{"parent_thread_id":"fixture-parent","subagent_kind":"worker"}`)
						require.True(t, service.IsCodexSubagentRequest(c, []byte(raw)))
					}
					c.Request.Header.Set("User-Agent", "codex_cli_rs/0.200.0")
					c.Request.Header.Set("originator", "codex_cli_rs")
					h.Responses(c)
					return rec.Code, rec.Body.String()
				}
				if tc.seed {
					status, reply := send(old, false)
					require.Equal(t, 200, status)
					require.Contains(t, reply, "fixture-task-reference-715")
				}
				n := len(sink.sent)
				status, body := send(tc.items, true)
				raw := ""
				if len(sink.sent) > n {
					raw = gjson.Get(sink.sent[n], "input").Raw
				}
				has := func(key string) bool { return strings.Contains(raw, key) }
				require.Equal(t, 200, status, "error category %s", gjson.Get(body, "error.code").String())
				require.Equal(t, 1, len(sink.sent)-n)
				expected := []string{}
				switch tc.name {
				case "old_then_fresh", "summary_and_fresh", "plain_history":
					require.True(t, has("new independent user task"))
				case "clear_alone", "old_then_clear", "summary_then_clear":
					expected = []string{text}
				case "many_new_agents", "two_agent_last_known", "two_and_blank":
					expected = []string{other, opaque}
				case "two_agent_first_known":
					expected = []string{opaque, other}
				case "duplicate":
					expected = []string{opaque, opaque}
				case "top_with_suffix":
					expected = []string{top}
				default:
					expected = []string{opaque}
				}
				var sent []string
				for _, item := range gjson.Parse(raw).Array() {
					if item.Get("type").String() == "agent_message" {
						sent = append(sent, item.Raw)
					}
				}
				require.Len(t, sent, len(expected))
				for i, msg := range expected {
					require.JSONEq(t, msg, sent[i])
				}
				if tc.name == "trailing_tools" {
					require.Equal(t, 1, strings.Count(raw, "fixture-previous-result"))
				}
				if tc.name == "old_then_fresh" || tc.name == "old_then_clear" || tc.name == "old_then_opaque" {
					require.True(t, has("Historical encrypted content omitted"))
				} else if tc.name != "summary_and_fresh" {
					require.False(t, has("Historical encrypted content omitted"))
				}
			})
		}
	}
}
