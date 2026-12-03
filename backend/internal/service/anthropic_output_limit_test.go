package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAnthropicGatewaysRejectImpossibleOutputCeiling(t *testing.T) {
	const responses = `{"model":"claude-opus-5-5","input":"hi","max_output_tokens":512,"reasoning":{"effort":"high"}}`
	const chat = `{"model":"claude-opus-5-5","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":512,"reasoning_effort":"high"}`
	// An OpenAI Responses floor must not inflate a limit for an Anthropic target.
	cfg := &config.Config{}
	cfg.Gateway.MinOutputTokens = 4096
	gateway, native := &GatewayService{cfg: cfg}, &OpenAIGatewayService{cfg: cfg}
	account := &Account{Platform: PlatformZhipu, Type: AccountTypeAPIKey, Credentials: map[string]any{
		"api_protocol":  APIProtocolAnthropic,
		"model_mapping": map[string]any{"claude-opus-5-5": "claude-opus-4-6"},
	}}
	ctx := context.Background()
	for _, route := range []string{"responses", "chat", "legacy chat on responses", "native legacy ingress", "native responses", "native chat"} {
		t.Run(route, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
			var err error
			switch route {
			case "responses":
				_, err = gateway.ForwardAsResponses(ctx, c, account, []byte(responses), nil)
			case "chat":
				_, err = gateway.ForwardAsChatCompletions(ctx, c, account, []byte(chat), nil)
			case "legacy chat on responses":
				_, err = gateway.ForwardAsResponses(ctx, c, account, []byte(chat), nil)
			case "native legacy ingress":
				_, err = native.Forward(ctx, c, account, []byte(chat))
			case "native responses":
				_, err = native.forwardResponsesViaNativeAnthropic(ctx, c, account, []byte(responses), "")
			case "native chat":
				_, err = native.forwardChatCompletionsViaNativeAnthropic(ctx, c, account, []byte(chat), "")
			}
			require.Error(t, err)
			require.Equal(t, http.StatusBadRequest, w.Code)
			require.Contains(t, w.Body.String(), "at least 1025")
		})
	}
}
