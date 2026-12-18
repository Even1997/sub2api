//go:build unit

package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"google.golang.org/grpc"
)

type desktopHTTPClient struct {
	normalizingPluginClient
	calls atomic.Int32
}

func (p *desktopHTTPClient) Forward(ctx context.Context, _ ...grpc.CallOption) (pluginv1.TransportPlugin_ForwardClient, error) {
	p.calls.Add(1)
	return &quality401PluginStream{ctx: ctx, frames: []*pluginv1.ForwardResponse{
		{Frame: &pluginv1.ForwardResponse_Start{Start: &pluginv1.ForwardResponseStart{StatusCode: 200, Headers: headersToPlugin(http.Header{"Content-Type": {"text/event-stream"}})}}},
		{Frame: &pluginv1.ForwardResponse_BodyChunk{BodyChunk: []byte(`data: {"type":"response.completed","response":{"id":"resp_plugin","usage":{"input_tokens":8,"output_tokens":1}}}` + "\n\n")}},
		{Frame: &pluginv1.ForwardResponse_End{End: &pluginv1.ForwardResponseEnd{}}},
	}}, nil
}

func bindDesktopTransport(t *testing.T, s *OpenAIGatewayService) *desktopHTTPClient {
	t.Helper()
	p := &desktopHTTPClient{}
	s.UseDesktopWSForTest()
	rt := s.pluginManager.route.Load().runtime
	rt.api = p
	rt.configEnabled.Store(false)
	require.NoError(t, rt.validateAndApplyConfig(t.Context(), []byte(`{"enabled":true}`)))
	return p
}

func TestDesktopTransportWSGuards(t *testing.T) {
	for _, name := range []string{"eligible", "http_only", "default", "disabled", "unavailable", "draining", "untrusted", "other_plugin", "other_manifest", "implicit_ws", "force_http", "bridge", "passthrough", "request_proxy", "excel", "siwc", "managed", "prism", "node_owner", "legacy_router"} {
		t.Run(name, func(t *testing.T) {
			s, _ := continuityService()
			bindDesktopTransport(t, s)
			route := s.pluginManager.route.Load()
			rt := route.runtime
			a := wsSSETestAccount()
			switch name {
			case "http_only":
				rt.wsUpgrade = false
			case "default":
				s.cfg.Plugins.CodexDesktopNativeWS = false
			case "disabled":
				require.NoError(t, rt.validateAndApplyConfig(t.Context(), []byte(`{"enabled":false}`)))
			case "unavailable":
				route.runtime = nil
			case "draining":
				rt.draining.Store(true)
			case "untrusted":
				rt.installation.SignatureStatus = ""
			case "other_plugin":
				rt.installation.PluginKey = "other"
			case "other_manifest":
				rt.installation.Manifest.ID = "other"
			case "implicit_ws":
				delete(a.Extra, "openai_oauth_responses_websockets_v2_enabled")
				s.cfg.Gateway.OpenAIWS.IngressModeDefault = OpenAIWSIngressModeCtxPool
			case "force_http":
				a.Extra["openai_ws_force_http"] = true
			case "bridge":
				a.Extra["openai_oauth_responses_websockets_v2_mode"] = "http_bridge"
			case "passthrough":
				a.Extra["openai_oauth_responses_websockets_v2_mode"] = "passthrough"
			case "request_proxy":
				a.Extra[OpenAIProxyModeKey] = OpenAIProxyModeRequest
			case "excel":
				a.Extra["openai_excel_bps"] = true
			case "siwc":
				a.Extra[OpenAISIWCEnabledKey] = true
			case "managed":
				a.AuthConnectionID = "managed"
			case "prism":
				a.Extra["openai_prism_browser"] = true
			case "node_owner":
				s.cfg.Runtime.WSNodeOwner.Enabled = true
			case "legacy_router":
				s.cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = false
			}
			want := name == "eligible"
			require.True(t, s.IsOpenAIOAuthRoutedToPlugin(a))
			require.False(t, s.ordinaryCodexOAuth(a, "gpt-5.1"), "HTTP plugin delivery cannot become native HTTP evidence")
			require.Equal(t, want, s.continuityRoute(a, "gpt-5.1"))
			require.Equal(t, !want, s.pluginRequiresHTTP(a, []byte(wsSSETestRequest), route))
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
			d := s.resolveOpenAIHTTPWSSSEDecision(c, a, []byte(wsSSETestRequest), s.getOpenAIWSProtocolResolver().Resolve(a))
			require.Equal(t, want, d.Reason == openAIOAuthWSSSEAccelerationReason)
		})
	}
}

func TestDesktopTransportWSFollowup(t *testing.T) {
	up, peer := startKeyAdmissionWSServer(t)
	d := &wsSSETestDialer{conn: &coderOpenAIWSClientConn{conn: up}}
	s := wsSSETestService(t, d, &httpUpstreamRecorder{})
	defer up.CloseNow()
	p := bindDesktopTransport(t, s)
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	server, done := startPassthroughLifecycleServer(t, ctx, s, wsSSETestAccount())
	defer server.Close()
	client := dialPassthroughLifecycleClientWithPayload(t, server, `{"type":"response.create","model":"gpt-5.1","store":false,"input":[{"role":"user","content":"hello"}]}`)
	defer client.CloseNow()
	for turn, id := range []string{"resp_first", "resp_second"} {
		if turn == 1 {
			require.NoError(t, client.Write(ctx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.1","store":false,"previous_response_id":"resp_first","input":[{"type":"function_call_output","call_id":"call_1","output":"ok"}]}`)))
		}
		_, body, err := peer.Read(ctx)
		require.NoError(t, err)
		require.Equal(t, "response.create", gjson.GetBytes(body, "type").String())
		output := "[]"
		if turn == 0 {
			output = `[{"type":"function_call","name":"lookup","call_id":"call_1","arguments":"{}"}]`
		} else {
			require.Equal(t, "resp_first", gjson.GetBytes(body, "previous_response_id").String())
			require.Equal(t, "call_1", gjson.GetBytes(body, "input.0.call_id").String())
		}
		require.NoError(t, peer.Write(ctx, coderws.MessageText, []byte(`{"type":"response.completed","response":{"id":"`+id+`","model":"gpt-5.1","output":`+output+`,"usage":{"input_tokens":1,"output_tokens":1}}}`)))
		frame, err := readPassthroughLifecycleFrame(t, client, 2*time.Second)
		require.NoError(t, err)
		require.Equal(t, id, gjson.GetBytes(frame, "response.id").String())
	}
	require.NoError(t, client.Close(coderws.StatusNormalClosure, "done"))
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	require.EqualValues(t, 1, d.calls.Load())
	require.Zero(t, p.calls.Load())
}

func TestDesktopTransportSSE(t *testing.T) {
	for _, name := range []string{"accelerated", "acceleration_off", "host_off", "handshake_426", "payload_limit", "unauthorized", "forbidden", "rate_limit", "lost_after_write"} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
			conn := &openAIWSCaptureConn{}
			d := &wsSSETestDialer{conn: conn}
			httpOut := &httpUpstreamRecorder{}
			s := wsSSETestService(t, d, httpOut)
			p := bindDesktopTransport(t, s)
			a := wsSSETestAccount()
			var wantHTTP, wantWrites int
			wantDial := 1
			switch name {
			case "accelerated":
				conn.events = [][]byte{[]byte(`{"type":"response.completed","response":{"id":"resp_ws","usage":{"input_tokens":7,"output_tokens":1}}}`)}
				wantWrites = 1
			case "acceleration_off":
				a.Extra["openai_oauth_ws_sse_acceleration"] = false
				wantHTTP, wantDial = 1, 0
			case "host_off":
				s.cfg.Plugins.CodexDesktopNativeWS = false
				wantHTTP, wantDial = 1, 0
			case "payload_limit":
				s.cfg.Gateway.OpenAIWS.SSEAccelerationMaxPayloadBytes = 32
				wantHTTP = 1
			case "lost_after_write":
				wantWrites = 1
			default:
				d.conn = nil
				d.err = errors.New("upgrade refused")
				d.status = map[string]int{"handshake_426": 426, "unauthorized": 401, "forbidden": 403, "rate_limit": 429}[name]
				if d.status == 426 {
					wantHTTP = 1
				}
			}
			res, err := s.Forward(t.Context(), c, a, []byte(wsSSETestRequest))
			if name == "unauthorized" {
				var failover *UpstreamFailoverError
				require.ErrorAs(t, err, &failover)
				require.True(t, failover.ShouldRetryNextAccount())
				require.False(t, failover.RetryableOnSameAccount)
				require.False(t, c.Writer.Written())
				require.True(t, s.isOpenAIAccountRuntimeBlocked(a))
			}
			if wantHTTP == 1 {
				require.NoError(t, err)
				require.False(t, res.OpenAIWSMode)
				require.Contains(t, rec.Body.String(), "resp_plugin")
				require.Equal(t, 8, res.Usage.InputTokens)
			} else if name == "accelerated" {
				require.NoError(t, err)
				require.True(t, res.OpenAIWSMode)
				require.Contains(t, rec.Body.String(), "resp_ws")
				require.Equal(t, 7, res.Usage.InputTokens)
			} else {
				require.Error(t, err)
			}
			require.Nil(t, httpOut.lastReq)
			require.EqualValues(t, wantHTTP, p.calls.Load())
			require.EqualValues(t, wantDial, d.calls.Load())
			conn.mu.Lock()
			defer conn.mu.Unlock()
			require.Len(t, conn.writes, wantWrites)
		})
	}
}

func TestDesktopWSPoolIsolation(t *testing.T) {
	s, _ := continuityService()
	bindDesktopTransport(t, s)
	a := continuityAccount()
	old := s.pluginManager.route.Load()
	first := openAIWSAcquireRequest{Account: a, WSURL: "wss://chatgpt.com/backend-api/codex/responses", desktop: desktopWSBinding{s.pluginManager, old}}
	other := first
	other.desktop = desktopWSBinding{}
	require.False(t, sameOpenAIWSPrewarmTarget(first, other))
	require.True(t, first.desktop.valid(a))
	bindDesktopTransport(t, s)
	first.desktop.manager.route.Store(s.pluginManager.route.Load())
	other.desktop = desktopWSBinding{s.pluginManager, s.pluginManager.route.Load()}
	require.False(t, first.desktop.valid(a))
	require.False(t, sameOpenAIWSPrewarmTarget(first, other))
	pool := newOpenAIWSConnPool(s.cfg)
	defer pool.Close()
	_, err := pool.Acquire(t.Context(), first)
	require.ErrorIs(t, err, errDesktopWSUnavailable)
}

func TestDesktopWSAnchorCannotBypassHTTPOnlyPlugin(t *testing.T) {
	s, a := anchorTestService()
	p := bindDesktopTransport(t, s)
	a.Extra["openai_oauth_responses_websockets_v2_mode"] = OpenAIWSIngressModeCtxPool
	s.pluginManager.route.Load().runtime.wsUpgrade = false
	c := anchorTestContext(1, "desktop-anchor")
	SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
	_, err := s.forwardOpenAIWSV2(t.Context(), c, a, nil, "", "", "test", OpenAIWSProtocolDecision{
		Transport: OpenAIUpstreamTransportResponsesWebsocketV2, Reason: "private_astra_ws_anchor",
	}, false, false, "gpt-6-astra", "gpt-6-astra", time.Now(), 1, "", nil)
	require.ErrorIs(t, err, errDesktopWSUnavailable)
	require.Zero(t, p.calls.Load())
}

func TestDesktopTransportUnauthorizedRetryGuards(t *testing.T) {
	for _, tc := range []struct {
		name, input string
		initial     bool
	}{
		{"later", wsSSETestRequest, false},
		{"pointer", `{"input":"continue","previous_response_id":"resp_old"}`, true},
		{"tools", `{"input":[{"type":"function_call_output","call_id":"call_a","output":"done"}]}`, true},
		{"file", `{"input":[{"role":"user","content":[{"type":"input_image","file_id":"file-1"}]}]}`, true},
		{"encrypted", `{"input":[{"role":"user","content":"continue","encrypted_content":"opaque"}]}`, true},
		{"history", `{"input":[{"role":"assistant","content":"previous answer"},{"role":"user","content":"next question"}]}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := continuityService()
			a := wsSSETestAccount()
			invalidator := &tokenCacheInvalidatorRecorder{}
			s.rateLimitService = &RateLimitService{tokenCacheInvalidator: invalidator}
			failure := s.oauthWSHandshakeFailure(t.Context(), a, "gpt-5.1", tc.initial, []byte(tc.input))
			require.NotNil(t, failure)
			require.False(t, failure.ShouldRetryNextAccount())
			require.True(t, s.isOpenAIAccountRuntimeBlocked(a))
			require.Equal(t, []*Account{a}, invalidator.accounts)
		})
	}
	s, _ := continuityService()
	a := wsSSETestAccount()
	a.Extra[OpenAISIWCEnabledKey] = true
	require.Nil(t, s.oauthWSHandshakeFailure(t.Context(), a, "gpt-5.1", true, []byte(wsSSETestRequest)))
	require.False(t, s.isOpenAIAccountRuntimeBlocked(a))
}
