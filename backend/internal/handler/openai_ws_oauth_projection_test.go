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
	const prior = `{"type":"custom_tool_call","call_id":"ctc_prior","name":"editor","input":"edit"},{"type":"custom_tool_call_output","call_id":"ctc_prior","output":"already saved"},`
	const user = `{"role":"user","content":"continue"}`
	response := func(id, output string) *http.Response {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}},
			Body: io.NopCloser(strings.NewReader(`data: {"type":"response.completed","response":{"id":"` + id + `","status":"completed","output":[` + output + `],"usage":{"input_tokens":10,"output_tokens":1}}}` + "\n\n"))}
	}
	for _, tc := range []struct {
		name, history, delta string
		valid                bool
	}{
		{"short", "", result, true},
		{"long", prior + strings.Repeat(user+",", 554), result + "," + user, true},
		{"custom", "", strings.Replace(result, "function_call_output", "custom_tool_call_output", 1), true},
		{"disabled", "", result, false},
		{"model_changed", "", result, false},
		{"missing_result", "", user, false},
		{"foreign_result", "", strings.Replace(result, "call_pending", "other", 1), false},
		{"unissued_call", "", prior + result, false},
		{"duplicate_result", "", result + "," + result, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issued, setting := call, "true"
			if tc.name == "custom" {
				issued = `{"type":"custom_tool_call","call_id":"call_pending","name":"editor","input":"edit","status":"completed"}`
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
			issue715WSSend(t, h.clientConn, frame+`"input":[`+tc.history+user+`]}`)
			first := issue715WSRead(t, h.clientConn)
			require.Equal(t, "resp_1", gjson.GetBytes(first, "response.id").String(), string(first))
			next := frame + `"previous_response_id":"resp_1","input":[` + tc.delta + `]}`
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
			require.False(t, gjson.GetBytes(bodies[1], "previous_response_id").Exists())
			pair := `["function_call","function_call_output"]`
			if tc.name == "custom" {
				pair = `["custom_tool_call","custom_tool_call_output"]`
			}
			require.Equal(t, pair, gjson.GetBytes(bodies[1], `input.#(call_id=="call_pending")#.type`).Raw)
			if tc.name == "long" {
				require.Len(t, gjson.GetBytes(bodies[1], "input").Array(), 560)
				require.Equal(t, "already saved", gjson.GetBytes(bodies[1], "input.1.output").String())
			}
			issue715WSSend(t, h.clientConn, frame+`"previous_response_id":"resp_2","input":[`+user+`]}`)
			third := issue715WSRead(t, h.clientConn)
			require.Equal(t, "resp_3", gjson.GetBytes(third, "response.id").String(), string(third))
			_, _, bodies = upstream.snapshot()
			require.Len(t, bodies, 3)
			require.Equal(t, pair, gjson.GetBytes(bodies[2], `input.#(call_id=="call_pending")#.type`).Raw)
		})
	}
}
