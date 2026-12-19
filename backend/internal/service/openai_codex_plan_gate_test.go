//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const planGateInput = `{"type":"response.create","model":"gpt-6.3-astra","input":"hello"}`
const planGateModel = "gpt-6.3-astra"
const planGateMessage = "The 'gpt-6.3-astra' model is not supported when using Codex with a ChatGPT account."
const planGateError = `{"type":"invalid_request_error","code":"model_not_found","message":"` + planGateMessage + `"}`
const planGateBare = `{"type":"error","error":` + planGateError + `}`
const planGateFailed = `{"type":"response.failed","response":{"status":"failed","error":` + planGateError + `}}`

func TestCodexPlanGatedTransports(t *testing.T) {
	for _, path := range []string{"responses", "passthrough", "chat", "chat-buffered", "messages", "messages-buffered", "responses-buffered", "passthrough-buffered", "ws-bridge", "responses-json", "passthrough-json"} {
		for _, event := range []string{planGateBare, planGateFailed} {
			t.Run(path+"/"+parsePlanGateEventType(event), func(t *testing.T) {
				repo := &modelNotFoundAccountRepoStub{}
				a := openAICodexPlanGatedOAuthAccount()
				s := &OpenAIGatewayService{accountRepo: repo, rateLimitService: &RateLimitService{accountRepo: repo}, cfg: newOpenAIWSV2TestConfig(), toolCorrector: NewCodexToolCorrector()}
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				body := "data: " + event + "\n\n"
				resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body))}
				if strings.HasSuffix(path, "-json") {
					resp.Header.Set("Content-Type", "application/json")
					resp.Body = io.NopCloser(strings.NewReader(event))
				}
				var err error
				start := time.Now()
				switch path {
				case "responses":
					_, err = s.handleStreamingResponse(context.Background(), resp, c, a, start, planGateModel, planGateModel)
				case "passthrough":
					_, err = s.handleStreamingResponsePassthrough(context.Background(), resp, c, a, start, planGateModel, planGateModel)
				case "chat":
					_, err = s.handleChatStreamingResponse(resp, c, a, planGateModel, planGateModel, planGateModel, start, 0)
				case "chat-buffered":
					_, err = s.handleChatBufferedStreamingResponse(resp, c, a, planGateModel, planGateModel, planGateModel, start)
				case "messages":
					_, err = s.handleAnthropicStreamingResponse(resp, c, a, planGateModel, planGateModel, planGateModel, start)
				case "messages-buffered":
					_, err = s.handleAnthropicBufferedStreamingResponse(resp, c, a, planGateModel, planGateModel, planGateModel, start)
				case "responses-buffered", "responses-json":
					_, err = s.handleNonStreamingResponse(context.Background(), resp, c, a, planGateModel, planGateModel)
				case "passthrough-buffered", "passthrough-json":
					_, err = s.handleNonStreamingResponsePassthrough(context.Background(), resp, c, a, planGateModel, planGateModel)
				case "ws-bridge":
					s.httpUpstream = &httpUpstreamRecorder{resp: resp}
					payload := []byte(planGateInput)
					_, err = s.proxyOpenAIWSHTTPBridgeTurn(context.Background(), c, a, "sk-test", payload, len(payload), planGateModel, "", "", "", "", 1, func([]byte) error { t.Fatal("error written before failover"); return nil })
				}
				var failure *UpstreamFailoverError
				require.ErrorAs(t, err, &failure)
				require.Equal(t, 400, failure.StatusCode)
				require.False(t, failure.RetryableOnSameAccount)
				require.True(t, failure.ShouldRetryNextAccount())
				require.False(t, failure.ShouldReportAccountScheduleFailure())
				require.True(t, IsOpenAICompatibleModelNotFound400(failure.ResponseBody))
				require.False(t, c.Writer.Written())
				require.Len(t, repo.modelRateLimitCalls, 1)
				require.Equal(t, planGateModel, repo.modelRateLimitCalls[0].scope)
				require.Equal(t, upstreamCodexPlanGatedModelReason, repo.modelRateLimitCalls[0].reason)
				require.Zero(t, repo.tempCalls)
			})
		}
	}
}

func parsePlanGateEventType(event string) string {
	kind, _, _ := parseOpenAIWSEventEnvelope([]byte(event))
	return kind
}

func TestCodexPlanGatedWSIngress(t *testing.T) {
	for _, mode := range []string{OpenAIWSIngressModeCtxPool, OpenAIWSIngressModePassthrough, "ws-upstream"} {
		for _, event := range []string{planGateBare, planGateFailed} {
			t.Run(mode+"/"+parsePlanGateEventType(event), func(t *testing.T) {
				a := openAICodexPlanGatedOAuthAccount()
				a.Concurrency = 1
				a.Credentials = openAIWSQuotaTestCredentials(a.Type, "")
				a.Extra = map[string]any{"openai_oauth_responses_websockets_v2_mode": mode}
				repo := &modelNotFoundAccountRepoStub{}
				cfg := passthroughLifecycleConfig()
				cfg.Gateway.OpenAIWS.OAuthEnabled = true
				upstream := newStagedPassthroughConn()
				s := newPassthroughLifecycleService(cfg, upstream)
				s.accountRepo = &stubOpenAIAccountRepo{accounts: []Account{*a}}
				s.rateLimitService = &RateLimitService{accountRepo: repo}
				if mode != OpenAIWSIngressModePassthrough {
					pool := newOpenAIWSConnPool(cfg)
					defer pool.Close()
					pool.setClientDialerForTest(&openAIWSCaptureDialer{conn: &openAIWSCaptureConn{events: [][]byte{[]byte(event)}}})
					s.openaiWSPool = pool
				} else {
					upstream.Send(event)
				}
				ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
				defer cancel()
				var err error
				if mode == "ws-upstream" {
					c := newKeyAdmissionGinContext()
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
					_, err = s.forwardOpenAIWSV2(ctx, c, a, map[string]any{"model": planGateModel, "input": "hello"}, "", "", "sk-test", OpenAIWSProtocolDecision{Transport: OpenAIUpstreamTransportResponsesWebsocketV2}, true, true, planGateModel, planGateModel, time.Now(), 1, "", nil)
				} else {
					_, conn := startKeyAdmissionWSServer(t)
					err = s.ProxyResponsesWebSocketFromClient(ctx, newKeyAdmissionGinContext(), conn, a, "sk-test", []byte(planGateInput), nil)
				}
				var failure *UpstreamFailoverError
				require.ErrorAs(t, err, &failure)
				require.Equal(t, 400, failure.StatusCode)
				require.False(t, failure.RetryableOnSameAccount)
				require.True(t, failure.ShouldRetryNextAccount())
				require.False(t, failure.ShouldReportAccountScheduleFailure())
				require.True(t, IsOpenAICompatibleModelNotFound400(failure.ResponseBody))
				require.Len(t, repo.modelRateLimitCalls, 1)
				require.Equal(t, planGateModel, repo.modelRateLimitCalls[0].scope)
			})
		}
	}
}

func TestCodexPlanGatedHTTPAndNegativeCases(t *testing.T) {
	repo := &modelNotFoundAccountRepoStub{}
	s := &OpenAIGatewayService{accountRepo: repo, rateLimitService: &RateLimitService{accountRepo: repo}}
	a := openAICodexPlanGatedOAuthAccount()
	raw := []byte(`{"detail":"` + planGateMessage + `"}`)
	require.True(t, s.shouldFailoverOpenAIUpstreamResponse(a, 400, planGateMessage, raw))
	require.True(t, shouldFailoverOpenAIPassthroughResponse(a, 400, raw))
	err := s.handleFailoverErrorResponsePassthrough(context.Background(), &http.Response{StatusCode: 400}, newKeyAdmissionGinContext(), a, []byte(planGateInput), raw)
	var failure *UpstreamFailoverError
	require.ErrorAs(t, err, &failure)
	require.False(t, failure.ShouldReportAccountScheduleFailure())
	require.Len(t, repo.modelRateLimitCalls, 1)
	require.Equal(t, planGateModel, repo.modelRateLimitCalls[0].scope)
	for _, event := range []string{
		strings.Replace(planGateBare, planGateMessage, "invalid input", 1),
		strings.TrimSuffix(planGateBare, "}"),
		strings.Replace(planGateBare, "model_not_found", "content_policy_violation", 1),
		strings.Replace(planGateBare, `"error":`, `"status":429,"error":`, 1),
		`{"type":"response.failed","response":{"output":"` + planGateMessage + `","error":{"message":"unrelated"}}}`,
	} {
		require.False(t, isCodexPlanGatedEvent(a, []byte(event)))
	}
	a.Type = AccountTypeAPIKey
	require.False(t, isCodexPlanGatedEvent(a, []byte(planGateBare)))
	require.False(t, shouldFailoverOpenAIPassthroughResponse(a, 400, raw))
}

func TestCodexPlanGatedAfterOutput(t *testing.T) {
	for _, path := range []string{"responses", "passthrough", "messages", "chat"} {
		t.Run(path, func(t *testing.T) {
			repo := &modelNotFoundAccountRepoStub{}
			a := openAICodexPlanGatedOAuthAccount()
			s := &OpenAIGatewayService{rateLimitService: &RateLimitService{accountRepo: repo}, cfg: newOpenAIWSV2TestConfig(), toolCorrector: NewCodexToolCorrector()}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			body := "data: " + `{"type":"response.output_text.delta","delta":"visible","output_index":0,"content_index":0}` + "\n\ndata: " + planGateFailed + "\n\n"
			resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body))}
			var err error
			switch path {
			case "responses":
				_, err = s.handleStreamingResponse(context.Background(), resp, c, a, time.Now(), planGateModel, planGateModel)
			case "passthrough":
				_, err = s.handleStreamingResponsePassthrough(context.Background(), resp, c, a, time.Now(), planGateModel, planGateModel)
			case "messages":
				_, err = s.handleAnthropicStreamingResponse(resp, c, a, planGateModel, planGateModel, planGateModel, time.Now())
			case "chat":
				_, err = s.handleChatStreamingResponse(resp, c, a, planGateModel, planGateModel, planGateModel, time.Now(), 0)
			}
			var failure *UpstreamFailoverError
			require.NotErrorAs(t, err, &failure)
			require.Contains(t, rec.Body.String(), "visible")
			require.Len(t, repo.modelRateLimitCalls, 1)
		})
	}
}

func TestCodexPlanGatedImageStream(t *testing.T) {
	t.Setenv("SUB2API_IMAGES_MAIN_MODEL", "gpt-5.4-mini")
	for _, rejected := range []string{"gpt-image-2.5-flare", "gpt-5.4-mini"} {
		repo := &modelNotFoundAccountRepoStub{}
		s := &OpenAIGatewayService{rateLimitService: &RateLimitService{accountRepo: repo}}
		c := newKeyAdmissionGinContext()
		event := strings.Replace(planGateFailed, planGateModel, rejected, 1)
		upstream := openAIImagesUpstreamErrorFromSSEPayload([]byte(event))
		require.Equal(t, 400, upstream.StatusCode)
		err := s.handleOpenAIImagesOAuthResponseError(WithOpenAIImagesEndpoint(context.Background()), c, openAICodexPlanGatedOAuthAccount(), "gpt-image-2.5-flare", "", &http.Response{}, c.Writer.Size(), upstream)
		var failure *UpstreamFailoverError
		if rejected == "gpt-5.4-mini" {
			require.NotErrorAs(t, err, &failure)
			require.Empty(t, repo.modelRateLimitCalls)
		} else {
			require.ErrorAs(t, err, &failure)
			require.Len(t, repo.modelRateLimitCalls, 1)
			require.Equal(t, rejected, repo.modelRateLimitCalls[0].scope)
		}
	}
}
