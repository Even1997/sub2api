//go:build unit

package handler

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// No upstream requests or real client data. The mock records the body immediately
// after the final native admission check.
func TestDispatchCompat409Probe(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const meta = `,"internal_chat_message_metadata_passthrough":{"fixture":true}`
	const normal = `{"type":"function_call","name":"read","call_id":"call_1","arguments":"{}"}`
	const result = `{"type":"function_call_output","call_id":"call_1","output":"fixture-value"}`
	add := func(item, field string) string { return strings.TrimSuffix(item, "}") + field + "}" }
	for _, tc := range []struct{ label, task, call, res string }{
		{"intact", issue715Agent, normal, result},
		{"metadata_agent", add(issue715Agent, meta), normal, result},
		{"metadata_call", issue715Agent, add(normal, meta), result},
		{"metadata_output", issue715Agent, normal, add(result, meta)},
		{"metadata_all", add(issue715Agent, meta), add(normal, meta), add(result, meta)},
		{"metadata_all_alias", add(issue715Agent, meta), add(strings.Replace(normal, `"read"`, `"python"`, 1), meta), add(result, meta)},
		{"metadata_nested", add(issue715Agent, meta), add(normal, meta), add(strings.Replace(result, "fixture-value", "internal_chat_message_metadata_passthrough", 1), meta)},
		{"alias", issue715Agent, strings.Replace(normal, `"read"`, `"python"`, 1), result},
		{"namespace_call", issue715Agent, add(normal, `,"namespace":"local"`), result},
		{"namespace_result", issue715Agent, normal, add(result, `,"namespace":"local"`)},
		{"call_id", issue715Agent, add(normal, `,"id":"fc_123"`), result},
		{"out_id", issue715Agent, normal, add(result, `,"id":"fco_123"`)},
		{"call_status", issue715Agent, add(normal, `,"status":"completed"`), result},
		{"unicode", issue715Agent, normal, strings.Replace(result, "fixture-value", "fixture-<a>&你好", 1)},
	} {
		t.Run(tc.label, func(t *testing.T) {
			settings := service.NewSettingService(&omit409SettingsRepo{enabled: true}, &config.Config{})
			sink := &dispatchProbeHTTP{}
			account := issue715Accounts()[1]
			if !account.IsOpenAIOAuthLike() {
				t.Fatal("requires OAuth")
			}
			h := newOpenAIResponsesFailoverTestHandlerWithSettingsAndCache(t, sink, nil, settings, account)
			h.cfg.Gateway.OpenAIAgentDispatchMode = "enforce"
			inp := []string{`{"type":"message","role":"user","content":"synthetic new task"}`, tc.task, tc.call, tc.res, strings.Replace(issue715Agent, "fixture-task-reference-715", "fake-b", 1), strings.Replace(issue715Agent, "fixture-task-reference-715", "fake-c", 1)}
			raw := fmt.Sprintf(`{"model":"gpt-6.3-astra","instructions":"synthetic","stream":true,"store":false,"input":[%s]}`, strings.Join(inp, ","))
			c, rec := newIssue715Context(t, raw)
			c.Request.Header.Set("session_id", "fixture-child")
			c.Request.Header.Set("x-openai-subagent", "worker")
			c.Request.Header.Set("x-codex-parent-thread-id", "fixture-parent")
			c.Request.Header.Set("User-Agent", "codex_cli_rs/0.200.0")
			c.Request.Header.Set("originator", "codex_cli_rs")
			h.Responses(c)
			t.Logf("SYNTH case=%s status=%d sent=%d code=%s", tc.label, rec.Code, len(sink.sent), gjson.Get(rec.Body.String(), "error.code").String())
			if tc.label == "alias" || tc.label == "metadata_all_alias" || tc.label == "namespace_result" {
				require.Equal(t, 409, rec.Code)
				require.Empty(t, sink.sent)
				require.Equal(t, "encrypted_agent_recovery_dispatch_integrity", gjson.Get(rec.Body.String(), "error.code").String())
				return
			}
			require.Equal(t, 200, rec.Code)
			require.Len(t, sink.sent, 1)
			actual := gjson.Get(sink.sent[0], "input").Array()
			require.Len(t, actual, len(inp))
			for i, item := range inp {
				var original map[string]json.RawMessage
				require.NoError(t, json.Unmarshal([]byte(item), &original))
				delete(original, "internal_chat_message_metadata_passthrough")
				expected, err := json.Marshal(original)
				require.NoError(t, err)
				require.JSONEq(t, string(expected), actual[i].Raw)
			}
		})
	}
}
