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
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestAgentDispatchPolicy(t *testing.T) {
	for _, tc := range []struct {
		mode    string
		group   int64
		enabled bool
		want    bool
	}{
		{"off", 3132, true, false},
		{"observe", 3132, true, false},
		{"enforce", 3131, true, false},
		{"enforce", 3132, true, true},
		{"enforce", 3132, false, true},
	} {
		t.Run(fmt.Sprintf("%s/%d/%t", tc.mode, tc.group, tc.enabled), func(t *testing.T) {
			settings := service.NewSettingService(&omit409SettingsRepo{enabled: tc.enabled}, &config.Config{})
			sink := &dispatchProbeHTTP{}
			h := newOpenAIResponsesFailoverTestHandlerWithSettingsAndCache(t, sink, nil, settings, issue715Accounts()[0])
			h.cfg.Gateway.OpenAIAgentDispatchMode = tc.mode
			h.cfg.Gateway.OpenAIAgentDispatchGroups = []int64{tc.group}
			raw := `{"model":"gpt-6.2-sol","store":false,"input":[{"role":"user","content":"inherited only"},` + issue715Agent + `]}`
			c, w := newIssue715Context(t, raw)
			c.Request.Header.Set("session_id", "dispatch-scope")
			c.Request.Header.Set("x-openai-agent-dispatch-mode", "enforce")
			h.Responses(c)
			require.Equal(t, 200, w.Code)
			require.Len(t, sink.sent, 1)
			require.Equal(t, tc.want, strings.Contains(sink.sent[0], "fixture-task-reference-715"))
			require.Equal(t, !tc.want, strings.Contains(sink.sent[0], "Historical encrypted content omitted"))
		})
	}
}

type dispatchRejectHTTP struct {
	service.HTTPUpstream
	status int
	sent   []string
}

func (u *dispatchRejectHTTP) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	b, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	u.sent = append(u.sent, string(b))
	if u.status == 0 {
		return nil, io.ErrUnexpectedEOF
	}
	raw := `{"error":{"code":"invalid_encrypted_content","message":"The encrypted content could not be verified."}}`
	if u.status != 400 {
		raw = `{"error":{"message":"upstream unavailable"}}`
	}
	return &http.Response{StatusCode: u.status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(raw))}, nil
}

func TestAgentDispatchNoFallbackReplay(t *testing.T) {
	for _, code := range []int{0, 400, 429, 503} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			settings := service.NewSettingService(&omit400SettingsRepo{enabled400: true, enabled409: true}, &config.Config{})
			sink := &dispatchRejectHTTP{status: code}
			h := newOpenAIResponsesFailoverTestHandlerWithSettingsAndCache(t, sink, nil, settings, issue715Accounts()...)
			h.cfg.Gateway.OpenAIAgentDispatchMode = "enforce"
			second := strings.Replace(issue715Agent, "fixture-task-reference-715", "fixture-second", 1)
			raw := `{"model":"gpt-6.2-sol","store":false,"input":[{"role":"user","content":"inherited only"},` + issue715Agent + "," + second + `,{"role":"user","content":" "}]}`
			c, w := newIssue715Context(t, raw)
			c.Request.Header.Set("session_id", "dispatch-noreplay")
			h.Responses(c)
			require.Len(t, sink.sent, 1)
			require.NotEqual(t, 200, w.Code)
			require.Contains(t, sink.sent[0], "fixture-task-reference-715")
			require.Contains(t, sink.sent[0], "fixture-second")
			require.NotContains(t, w.Body.String(), "fixture-task-reference-715")
		})
	}
}

// A real loopback client and provider, including the WS-to-HTTP bridge. The
// test provider will not acknowledge a task without its prior tool result.
func TestAgentDispatchSocket(t *testing.T) {
	for _, mode := range readableWSModes {
		for _, next := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/next=%t", mode, next), func(t *testing.T) {
				sink := &issue715WSOracle{}
				srv := sink.server(t)
				h := newOpenAIWSPassthroughHandlerHarnessWithKey(t, srv.URL,
					http.Header{"Session_id": {"fixture-ws715-session"}, "Thread-Id": {"fixture-ws715-thread"}},
					map[string]string{service.SettingKeyCyberSessionBlockEnabled: "false", service.SettingKeyOpenAI409OmitEncryptedHistoryEnabled: "true"},
					nil, func(key *service.APIKey) { key.AllowLongContext = true },
					func(a *service.Account, cfg *config.Config, _ *service.HTTPUpstream, _ *service.AccountRepository) {
						cfg.Gateway.OpenAIAgentDispatchMode = "enforce"
						cfg.Gateway.OpenAIWS.IngressInterTurnIdleTimeoutSeconds = 15
						a.ID, a.Priority = 1, 0
						a.Extra["openai_apikey_responses_websockets_v2_mode"] = mode
						a.Extra["codex_fingerprint_mode"] = "off"
						require.Equal(t, mode, a.ResolveOpenAIResponsesWebSocketV2Mode(cfg.Gateway.OpenAIWS.IngressModeDefault))
					})
				want := 1
				if next {
					issue715WSSend(t, h.clientConn, issue715WSCreate("", false))
					first := issue715WSRead(t, h.clientConn)
					require.Equal(t, "response.completed", gjson.GetBytes(first, "type").String())
					want++
				}
				body := issue715WSCreate("", true)
				issue715WSSend(t, h.clientConn, body)
				event := issue715WSRead(t, h.clientConn)
				require.Equal(t, "response.completed", gjson.GetBytes(event, "type").String())
				require.Contains(t, gjson.GetBytes(event, "response.output.0.content.0.text").String(), "already applied once")
				sink.mu.Lock()
				defer sink.mu.Unlock()
				require.Len(t, sink.frames, want)
				sent := sink.frames[want-1]
				require.JSONEq(t, issue715Agent, gjson.GetBytes(sent, "input.1").Raw)
				require.Equal(t, 1, strings.Count(string(sent), "ledger balance 18; applied once"))
				require.NotContains(t, string(sent), "Historical encrypted content omitted")
			})
		}
	}
}
