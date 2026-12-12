package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestPersistentReasoningRejectsMappedLegacyAstra(t *testing.T) {
	upstream := &httpUpstreamRecorder{}
	svc := newOpenAIImageGenerationControlTestService(upstream)
	c, _ := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.177.3")
	account := newOpenAIImageGenerationControlTestAccount()
	account.Credentials["model_mapping"] = map[string]any{"gpt-6.3-astra": "gpt-6-astra"}
	body := []byte(`{"model":"gpt-6.3-astra","input":"test","reasoning":{"experimental":{"persistent":{"deadline":"24h"}}},"tools":[{"type":"clock"}]}`)
	_, err := svc.Forward(context.Background(), c, account, body)
	require.ErrorAs(t, err, new(*InvalidPersistentReasoningError))
	require.Equal(t, http.StatusBadRequest, c.Writer.Status())
	require.Nil(t, upstream.lastReq)
}

func TestPersistentReasoningForward(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		upstream := &httpUpstreamRecorder{resp: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"id":"resp_test","model":"gpt-6.3-astra","output":[],"usage":{"input_tokens":1,"output_tokens":1}}`)),
		}}
		svc := newOpenAIImageGenerationControlTestService(upstream)
		c, _ := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.177.3")
		account := newOpenAIImageGenerationControlTestAccount()
		account.Extra = map[string]any{"openai_passthrough": passthrough}
		body := []byte(`{"model":"gpt-6.3-astra","input":"test","stream":false,"reasoning":{"effort":"persistent"},"tools":[{"type":"web_search"}]}`)
		body, _, err := ApplyAPIKeyOpenAIReasoningEffortPolicy(body, "", "", nil, "")
		require.NoError(t, err)
		result, err := svc.Forward(context.Background(), c, account, body)
		require.NoError(t, err)
		require.NotNil(t, result.ReasoningEffort)
		require.Equal(t, "persistent", *result.ReasoningEffort)
		sent := gjson.ParseBytes(upstream.lastBody)
		require.Equal(t, "gpt-6.3-astra", sent.Get("model").String())
		require.Equal(t, "24h", sent.Get("reasoning.experimental.persistent.deadline").String())
		require.False(t, sent.Get("reasoning.effort").Exists())
		require.Equal(t, "web_search", sent.Get("tools.0.type").String())
		require.Equal(t, "clock", sent.Get("tools.1.type").String())
	}
}
