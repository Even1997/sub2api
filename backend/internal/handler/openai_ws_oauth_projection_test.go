//go:build unit

package handler

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOAuthBridgeToolContinuation(t *testing.T) {
	const call = `{"type":"function_call","call_id":"call_pending","name":"lookup","arguments":"{}","status":"completed"}`
	const result = `{"type":"function_call_output","id":"old_invalid_id","call_id":"call_pending","output":"answer"}`
	metadataResult := strings.Replace(result, `"output":`, `"internal_chat_message_metadata_passthrough":{"private":true},"output":`, 1)
	const prior = `{"type":"custom_tool_call","call_id":"ctc_prior","name":"editor","input":"edit"},{"type":"custom_tool_call_output","call_id":"ctc_prior","output":"already saved"},`
	const user = `{"role":"user","content":"continue"}`
	const searchCall = `{"type":"tool_search_call","call_id":"search_1","status":"completed","execution":"client","arguments":{"query":"find"}}`
	const searchResult = `{"type":"tool_search_output","call_id":"search_1","status":"completed","execution":"client","tools":[]}`
	const mcpResult = `{"type":"mcp_tool_call_output","call_id":"other","output":"done"}`
	const mcpCall = `{"type":"mcp_tool_call","call_id":"other","name":"read","status":"completed","arguments":"{}"}`
	response := func(id, output string) *http.Response {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}},
			Body: io.NopCloser(strings.NewReader(`data: {"type":"response.completed","response":{"id":"` + id + `","status":"completed","output":[` + output + `],"usage":{"input_tokens":10,"output_tokens":1}}}` + "\n\n"))}
	}
	for _, tc := range []struct {
		name, history, delta string
		valid                bool
	}{
		{"short", "", result, true},
		{"result_alias_field", "", strings.Replace(result, "call_id", "tool_call_id", 1), true},
		{"named_delta", "", `{"type":"function_call_output","name":"task","output":"external note"},` + result, true},
		{"thread_delta", "", result + `,{"type":"function_call_output","name":"create_thread","retain_across_windows":true,"call_id":"","output":"external note"}`, true},
		{"named_only_cannot_replace", "", `{"type":"function_call_output","name":"task","output":"external note"}`, false},
		{"alias_field_foreign", "", `{"type":"function_call_output","tool_call_id":"other","output":"answer"}`, false},
		{"alias_field_mismatch", "", `{"type":"function_call_output","tool_call_id":"call_pending","name":"other","output":"answer"}`, false},
		{"null_output", "", strings.Replace(result, `"answer"`, "null", 1), false},
		{"external_input", `{"type":"function_call_output","name":"task","output":"external note"},`, result, true},
		{"alias_foreign", "", strings.Replace(result, "call_pending", "arbitrary_pending", 1), false},
		{"ambiguous_issuer", "", result, false},
		{"alias_384", strings.Repeat(user+",", 381), strings.Replace(result, "call_pending", "fc_pending", 1), true},
		{"duplicate_alias", "", result + "," + strings.Replace(result, "call_pending", "fc_pending", 1), false},
		{"metadata_487", strings.Repeat(user+",", 484), metadataResult, true},
		{"metadata_491", strings.Repeat(user+",", 487), metadataResult + "," + user, true},
		{"full_prefix", "", user + "," + call + "," + metadataResult, true},
		{"lite_namespace", "", result, true},
		{"metadata_foreign", "", strings.Replace(metadataResult, "call_pending", "foreign", 1), false},
		{"long", prior + strings.Repeat(user+",", 554), result + "," + user, true},
		{"custom", "", strings.Replace(result, "function_call_output", "custom_tool_call_output", 1), true},
		{"custom_legacy", "", result, true},
		{"prior_legacy", strings.Replace(prior, "custom_tool_call_output", "function_call_output", 1), result, true},
		{"string_input", "", result, true},
		{"parallel_search", "", result + "," + searchResult, true},
		{"parallel_mcp", "", result + "," + mcpResult, true},
		{"missing_search_tools", "", result + "," + strings.Replace(searchResult, `"tools":[]`, `"tools":null`, 1), false},
		{"failed_mcp", "", result + "," + strings.Replace(mcpResult, `"output"`, `"status":"failed","output"`, 1), false},
		{"orphan_search", "", result + "," + searchResult, false},
		{"orphan_mcp", "", result + "," + mcpResult, false},
		{"invented_search", "", result + "," + searchCall + "," + searchResult, false},
		{"duplicate_search", "", result + "," + searchResult + "," + searchResult, false},
		{"wrong_kind", "", strings.Replace(result, "function_call_output", "custom_tool_call_output", 1), false},
		{"disabled", "", result, false},
		{"model_changed", "", result, false},
		{"missing_result", "", user, false},
		{"foreign_result", "", strings.Replace(result, "call_pending", "other", 1), false},
		{"unissued_call", "", prior + result, false},
		{"duplicate_result", "", result + "," + result, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issued, setting := call, "true"
			if tc.name == "ambiguous_issuer" {
				issued += "," + strings.Replace(call, "call_pending", "fc_pending", 1)
			}
			custom := tc.name == "custom" || tc.name == "custom_legacy"
			if custom {
				issued = `{"type":"custom_tool_call","call_id":"call_pending","name":"editor","input":"edit","status":"completed"}`
			}
			if tc.name == "parallel_search" || tc.name == "duplicate_search" || tc.name == "missing_search_tools" {
				issued += "," + searchCall
			}
			if tc.name == "parallel_mcp" || tc.name == "failed_mcp" {
				issued += "," + mcpCall
			}
			if tc.name == "disabled" {
				setting = "false"
			}
			upstream := newAstraProCapturedUpstream(response("resp_1", issued), response("resp_2", ""), response("resp_3", ""))
			h := newOpenAIWSPassthroughHandlerHarnessWithKey(t, "http://fixture.invalid", http.Header{"Session-Id": {"fixture-session"}},
				map[string]string{service.SettingKeyOpenAI409OmitEncryptedHistoryEnabled: setting, service.SettingKeyCyberSessionBlockEnabled: "false"}, nil,
				func(k *service.APIKey) { k.AllowLongContext = true },
				func(a *service.Account, cfg *config.Config, transport *service.HTTPUpstream, _ *service.AccountRepository) {
					a.Type = service.AccountTypeOAuth
					a.Credentials = map[string]any{"access_token": "fixture-token", "chatgpt_account_id": "fixture-account"}
					a.Extra["openai_oauth_responses_websockets_v2_enabled"] = true
					a.Extra["openai_oauth_responses_websockets_v2_mode"] = service.OpenAIWSIngressModeCtxPool
					cfg.Gateway.OpenAIWS.OAuthEnabled = true
					cfg.Gateway.OpenAIWS.HTTPBridgeEnabled = true
					cfg.Gateway.OpenAIWS.HTTPBridgeThresholdBytes = 1
					*transport = upstream
				})
			defer h.clientConn.CloseNow()
			const frame = `{"type":"response.create","model":"gpt-6.3-astra","stream":true,"store":false,`
			firstInput := "[" + tc.history + user + "]"
			if tc.name == "string_input" {
				firstInput = `"first input"`
			}
			issue715WSSend(t, h.clientConn, frame+`"input":`+firstInput+`}`)
			first := issue715WSRead(t, h.clientConn)
			require.Equal(t, "resp_1", gjson.GetBytes(first, "response.id").String(), string(first))
			next := frame + `"previous_response_id":"resp_1","input":[` + tc.delta + `]}`
			if tc.name == "lite_namespace" {
				next = strings.Replace(next, `"input":`, `"client_metadata":{"ws_request_header_x_openai_internal_codex_responses_lite":"true"},"tools":[{"type":"namespace","name":"client","tools":[{"type":"function","name":"fetch"}]}],"input":`, 1)
			}
			if tc.name == "model_changed" {
				next = strings.Replace(next, "gpt-6.3-astra", "gpt-6.2-sol", 1)
			}
			issue715WSSend(t, h.clientConn, next)
			second := issue715WSRead(t, h.clientConn)
			_, _, bodies := upstream.snapshot()
			if !tc.valid {
				require.Len(t, bodies, 1)
				require.Equal(t, "error", gjson.GetBytes(second, "type").String())
				return
			}
			require.Equal(t, "resp_2", gjson.GetBytes(second, "response.id").String(), string(second))
			require.Len(t, bodies, 2)
			if tc.name == "external_input" || tc.name == "named_delta" || tc.name == "thread_delta" {
				require.Equal(t, 1, strings.Count(string(bodies[1]), "external note"))
			}
			require.NotContains(t, string(bodies[1]), "internal_chat_message_metadata_passthrough")
			if tc.name == "lite_namespace" {
				require.Equal(t, "client", gjson.GetBytes(bodies[1], `input.#(type=="additional_tools").tools.0.name`).Str)
			}
			if strings.HasPrefix(tc.name, "metadata_") {
				require.Equal(t, tc.name, "metadata_"+gjson.GetBytes(bodies[1], "input.#").String())
			}
			require.False(t, gjson.GetBytes(bodies[1], "previous_response_id").Exists())
			pair := `["function_call","function_call_output"]`
			if custom {
				pair = `["custom_tool_call","custom_tool_call_output"]`
			}
			require.Equal(t, pair, gjson.GetBytes(bodies[1], `input.#(call_id=="call_pending")#.type`).Raw)
			require.Equal(t, "answer", gjson.GetBytes(bodies[1], `input.#(output=="answer").output`).String())
			if tc.name == "parallel_search" {
				require.Equal(t, `["tool_search_call","tool_search_output"]`, gjson.GetBytes(bodies[1], `input.#(call_id=="search_1")#.type`).Raw)
			}
			if tc.name == "parallel_mcp" {
				require.Equal(t, `["mcp_tool_call","mcp_tool_call_output"]`, gjson.GetBytes(bodies[1], `input.#(call_id=="other")#.type`).Raw)
			}
			if tc.name == "prior_legacy" {
				require.Equal(t, "custom_tool_call_output", gjson.GetBytes(bodies[0], "input.1.type").String())
			}
			if tc.name == "long" {
				require.Len(t, gjson.GetBytes(bodies[1], "input").Array(), 560)
				require.Equal(t, "already saved", gjson.GetBytes(bodies[1], "input.1.output").String())
			}
			nextInput := "[" + user + "]"
			if tc.name == "string_input" {
				nextInput = `"follow up"`
			}
			issue715WSSend(t, h.clientConn, frame+`"previous_response_id":"resp_2","input":`+nextInput+`}`)
			third := issue715WSRead(t, h.clientConn)
			require.Equal(t, "resp_3", gjson.GetBytes(third, "response.id").String(), string(third))
			_, _, bodies = upstream.snapshot()
			require.Len(t, bodies, 3)
			require.Equal(t, pair, gjson.GetBytes(bodies[2], `input.#(call_id=="call_pending")#.type`).Raw)
			if tc.name == "string_input" {
				require.Equal(t, "first input", gjson.GetBytes(bodies[2], "input.0.content").String())
				require.Equal(t, "follow up", gjson.GetBytes(bodies[2], "input.3.content").String())
				require.Equal(t, "user", gjson.GetBytes(bodies[2], "input.3.role").String())
			}
		})
	}
}
