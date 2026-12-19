package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/requesttiming"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Both socket hops are local. Client receipt is the barrier before advancing
// the observation clock and releasing the next upstream event.
func TestWSSemanticFirstTokenNetwork(t *testing.T) {
	for _, tc := range []struct {
		mode, timing string
		wantFirst    int
	}{
		{OpenAIWSIngressModeCtxPool, "first_response", 40},
		{OpenAIWSIngressModePassthrough, "first_response", 40},
		{OpenAIWSIngressModeCtxPool, OpenAITTFTModeSemantic, 100},
		{OpenAIWSIngressModePassthrough, OpenAITTFTModeSemantic, 100},
		{OpenAIWSIngressModeCtxPool, OpenAITTFTModeVisible, 500},
		{OpenAIWSIngressModePassthrough, OpenAITTFTModeVisible, 500},
	} {
		t.Run(tc.mode+"/"+tc.timing, func(t *testing.T) {
			if tc.timing == OpenAITTFTModeSemantic {
				setSemanticTTFTTestMode(t)
			} else {
				// Exercise the real visible-mode callback even with the switch on.
				setStreamFirstResponseForTest(t, tc.timing == "first_response")
			}
			gin.SetMode(gin.TestMode)
			var tick atomic.Int64
			origin := time.Now()
			ctx, cancel := context.WithTimeout(requesttiming.WithClock(context.Background(), func() time.Time { return origin.Add(time.Duration(tick.Load()) * time.Millisecond) }), 3*time.Second)
			defer cancel()
			commands := make(chan string)
			submissions := make(chan struct{}, 3)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ws, err := coderws.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer func() { _ = ws.CloseNow() }()
				for {
					if _, _, err = ws.Read(ctx); err != nil {
						return
					}
					submissions <- struct{}{}
					for i := 0; i < 5; i++ {
						select {
						case e := <-commands:
							if ws.Write(ctx, coderws.MessageText, []byte(e)) != nil {
								return
							}
						case <-ctx.Done():
							return
						}
					}
				}
			}))
			defer upstream.Close()
			cfg := passthroughLifecycleConfig()
			cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
			account := passthroughLifecycleAccount()
			account.Extra["openai_apikey_responses_websockets_v2_mode"] = tc.mode
			account.Credentials["base_url"] = upstream.URL + "/v1"
			svc := &OpenAIGatewayService{cfg: cfg, cache: &stubGatewayCache{}, openaiWSResolver: NewOpenAIWSProtocolResolver(cfg), toolCorrector: NewCodexToolCorrector()}
			pool := newOpenAIWSConnPool(cfg)
			defer pool.Close()
			svc.openaiWSPool = pool
			results := make(chan *OpenAIForwardResult, 2)
			server, done := startPassthroughLifecycleServer(t, ctx, svc, account, &OpenAIWSIngressHooks{InitialTurnStartedAt: origin, AfterTurn: func(_ int, r *OpenAIForwardResult, e error) {
				if e == nil {
					results <- r
				}
			}})
			defer server.Close()
			client := dialPassthroughLifecycleClientWithPayload(t, server, `{"type":"response.create","model":"synthetic","input":"local"}`)
			defer func() { _ = client.CloseNow() }()
			var previousTrace string
			for turn := 0; turn < 2; turn++ {
				if turn > 0 {
					tick.Store(1000)
					require.NoError(t, client.Write(ctx, coderws.MessageText, []byte(`{"type":"response.create","model":"synthetic","input":"local"}`)))
				}
				select {
				case <-submissions:
				case <-ctx.Done():
					t.Fatal("missing local upstream submission")
				}
				for _, event := range []struct {
					ms   int
					data string
				}{
					{0, issue776RateLimits},
					{40, fmt.Sprintf(`{"type":"response.created","response":{"id":"resp_%d"}}`, turn)},
					{100, `{"type":"response.output_item.added","item":{"type":"reasoning","summary":[]}}`},
					{500, `{"type":"response.output_text.delta","delta":"later body"}`},
					{900, fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_%d","usage":{"input_tokens":1,"output_tokens":1}}}`, turn)},
				} {
					tick.Store(int64(turn*1000 + event.ms))
					select {
					case commands <- event.data:
					case <-ctx.Done():
						t.Fatal("upstream event blocked")
					}
					_, payload, err := client.Read(ctx)
					require.NoError(t, err)
					require.JSONEq(t, event.data, string(payload))
				}
				select {
				case result := <-results:
					require.NotNil(t, result.FirstTokenMs)
					require.Equal(t, tc.wantFirst, *result.FirstTokenMs)
					require.Equal(t, 900*time.Millisecond, result.Duration, "existing per-turn origin must remain unchanged")
					require.NotNil(t, result.turnTiming)
					result.turnTiming.WhenFinished(func(s requesttiming.Snapshot) {
						require.NotEqual(t, previousTrace, s.TraceID)
						previousTrace = s.TraceID
						o := requesttiming.DeriveContentObservation(s)
						require.Equal(t, "observed", o.Status)
						require.Nil(t, o.SSEEventFirstMS)
						require.Nil(t, o.ResponseByteFirstMS)
						require.Equal(t, 40.0, *o.UpstreamEventFirstMS)
						require.Equal(t, 100.0, *o.SemanticFirstMS)
						require.Equal(t, 100.0, *o.ReasoningFirstMS)
						require.Equal(t, 500.0, *o.VisibleTextFirstMS)
					})
					require.NotEmpty(t, previousTrace)
				case <-ctx.Done():
					t.Fatal("missing turn result")
				}
			}
			select {
			case <-submissions:
				t.Fatal("unexpected replay")
			default:
			}
			_ = client.CloseNow()
			cancel()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("forwarder did not stop")
			}
		})
	}
}
