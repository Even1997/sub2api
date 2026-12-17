//go:build unit

package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOpenAIMediaCapabilityIsolation(t *testing.T) {
	s := &OpenAIGatewayService{}
	account := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	ctx := context.Background()
	input := func(part string) []byte {
		return []byte(`{"model":"gpt-6.3-astra","input":[{"role":"user","content":[` + part + "]}]}")
	}
	video := input(`{"type":"input_video_reference","execution":"client","video_id":"clip"}`)
	audio := input(`{"type":"input_audio","audio_url":"data:audio/wav;base64,AA=="}`)
	hosted := input(`{"type":"input_video_reference","execution":"server","file_id":"file-a"}`)
	require.Equal(t, mediaAudio, openAIMediaRequirements(input(`{"type":"input\u005faudio","audio_url":"data:audio/wav;base64,AA=="}`)))
	key := mediaCacheKey(account, "gpt-6.3-astra", mediaClientVideo)
	s.mediaCapabilities.remember(account, "gpt-6.3-astra", mediaClientVideo)
	route := s.WithOpenAIMediaRequest(ctx, video)
	require.False(t, mediaRouteAllows(route, account, "gpt-6.3-astra"))
	require.True(t, openAIMediaRouteExcluded(route))
	require.True(t, mediaRouteAllows(route, account, "another-model"))
	for _, body := range [][]byte{audio, hosted, input(`{"type":"input_text","text":"video_read input_audio"}`)} {
		require.True(t, mediaRouteAllows(s.WithOpenAIMediaRequest(ctx, body), account, "gpt-6.3-astra"))
	}
	require.False(t, openAIMediaInitialInputCanReplay(ctx, hosted))
	require.False(t, openAIMediaInitialInputCanReplay(ctx, []byte(`{"input":[{"type":"video_read_call_output","call_id":"v"}]}`)))
	s.mediaCapabilities.until[key] = time.Now().Add(-time.Minute)
	require.True(t, mediaRouteAllows(route, account, "gpt-6.3-astra"))
}

func TestOpenAIMediaRejectionRequiresProviderAndMatchingRequest(t *testing.T) {
	for _, tc := range []struct {
		status         int
		message        string
		required, want openAIMediaCapability
	}{
		{400, "Unsupported tool type: video_read", mediaClientVideo, mediaClientVideo},
		{400, "This route does not support video_read.", mediaHostedVideo, mediaHostedVideo},
		{400, "Unsupported tool type: video_read_extra", mediaClientVideo, 0},
		{400, "Unsupported tool type: video_read", mediaAudio, 0},
		{429, "Unsupported tool type: video_read", mediaClientVideo, 0},
		{400, "Unsupported content type: input_audio", mediaAudio, mediaAudio},
		{400, "This route does not support video audio", mediaClientVideo | mediaSoundtrack, mediaSoundtrack},
	} {
		body, err := json.Marshal(map[string]any{"error": map[string]string{"message": tc.message, "type": "invalid_request_error"}})
		require.NoError(t, err)
		require.Equal(t, tc.want, mediaRejection(tc.status, body, tc.required), tc.message)
	}
}

func TestOpenAIMediaRejectsAmbiguousReplayAndConflictingErrors(t *testing.T) {
	s := &OpenAIGatewayService{}
	a := &Account{ID: 41, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	const input = `"input":[{"role":"user","content":[{"type":"input_audio","audio_url":"data:audio/wav;base64,AA=="}]}]`
	const rejection = `{"type":"invalid_request_error","message":"Unsupported content type: input_audio"}`
	mixed := []byte(`{` + input + `,"messages":[{"role":"tool","tool_call_id":"old","content":"result"}]}`)
	ctx := s.WithOpenAIMediaRequest(t.Context(), mixed)
	failure := s.observeMediaEvent(ctx, nil, a, "model", nil, []byte(`{"type":"error","error":`+rejection+`}`), true)
	require.NotNil(t, failure)
	assert.False(t, failure.ShouldRetryNextAccount())
	for _, extra := range []string{
		`"status_code":429`, `"status":503`, `"response":{"status_code":429}`,
		`"response":{"error":{"type":"rate_limit_error"}}`,
		`"response":{"status":"completed"}`,
		`"choices":[{"message":{"content":"already delivered"}}]`,
	} {
		assert.Zero(t, mediaRejection(400, []byte(`{"error":`+rejection+`,`+extra+`}`), mediaAudio), extra)
	}
}

func TestOpenAIMediaEventFailoverBoundaries(t *testing.T) {
	s := &OpenAIGatewayService{}
	a := &Account{ID: 41, Type: AccountTypeAPIKey, Platform: PlatformOpenAI}
	const model = "gpt-6.3-astra"
	event := []byte(`{"type":"response.failed","response":{"error":{"type":"invalid_request_error","message":"This route does not support video_read."}}}`)
	for _, tc := range []struct {
		name, input      string
		fresh, wantRetry bool
	}{
		{"client first", `[{"role":"user","content":[{"type":"input_video_reference","execution":"client","video_id":"clip"}]}]`, true, true},
		{"owner file", `[{"role":"user","content":[{"type":"input_video_reference","execution":"server","file_id":"file-x"}]}]`, true, false},
		{"read receipt", `[{"type":"video_read_call_output","execution":"client","call_id":"call-x","output":{"audio":{"audio_url":"data:audio/wav;base64,AA=="}}}]`, true, false},
		{"after client output", `[{"role":"user","content":[{"type":"input_video_reference","execution":"client","video_id":"clip"}]}]`, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := s.WithOpenAIMediaRequest(t.Context(), []byte(`{"model":"gpt-6.3-astra","input":`+tc.input+"}"))
			err := s.observeMediaEvent(ctx, nil, a, model, nil, event, tc.fresh)
			require.NotNil(t, err)
			require.Equal(t, tc.wantRetry, err.ShouldRetryNextAccount())
			require.False(t, err.ShouldReportAccountScheduleFailure())
		})
	}
}

func TestOpenAIMediaHTTPRejectionFollowsAccountAndSessionBoundaries(t *testing.T) {
	const model = "gpt-6.3-astra"
	const failure = `{"error":{"type":"invalid_request_error","message":"Unsupported content type: input_audio"}}`
	const input = `"input":[{"role":"user","content":[{"type":"input_audio","audio_url":"data:audio/wav;base64,AA=="}]}]`
	for _, tc := range []struct {
		name, extra string
		retry       bool
	}{
		{"fresh", "", true},
		{"anchored", `"previous_response_id":"resp_keep",`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"model":"gpt-6.3-astra",` + tc.extra + input + "}")
			upstream := &httpUpstreamSequenceRecorder{responses: []*http.Response{{
				StatusCode: 400, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(failure)),
			}}}
			s := newStreamLineageHTTPService(upstream)
			a := newStreamLineageHTTPAccount()
			c, rec := newStreamLineageTestContext("media")
			ctx := s.WithOpenAIMediaRequest(t.Context(), body)
			c.Request = c.Request.WithContext(ctx)
			_, err := s.Forward(ctx, c, a, body)
			require.Equal(t, 1, upstream.callCount)
			var failureErr *UpstreamFailoverError
			require.ErrorAs(t, err, &failureErr)
			require.Equal(t, tc.retry, failureErr.ShouldRetryNextAccount())
			require.Equal(t, OpenAIMediaUnsupportedReason, failureErr.Reason)
			require.Empty(t, rec.Body.String())
			require.Equal(t, !tc.retry, mediaRouteAllows(ctx, a, model))
			a.ID++
			require.True(t, mediaRouteAllows(ctx, a, model))
		})
	}
	require.Zero(t, mediaRejection(400, []byte(`{"usage":{"input_tokens":1},`+failure[1:]), mediaAudio))
	require.Zero(t, mediaRejection(400, []byte(strings.Replace(failure, `"type"`, `"status":429,"type"`, 1)), mediaAudio))
}
