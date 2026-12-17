package service

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestIsOpenAIImagesSafetyRefusal(t *testing.T) {
	const safetyMsg = "Your request was rejected by the safety system. If you believe this is an error, contact us at help.openai.com and include the request ID b553d2f5."
	tests := []struct {
		name string
		err  *OpenAIImagesUpstreamError
		want bool
	}{
		{name: "nil", err: nil, want: false},
		{
			name: "issue 8992: 400 safety system message without type or code",
			err:  openAIImagesUpstreamErrorFromHTTP(http.StatusBadRequest, nil, []byte(`{"error":{"message":"`+safetyMsg+`"}}`)),
			want: true,
		},
		{
			name: "400 safety system message with numeric code 400",
			err:  openAIImagesUpstreamErrorFromHTTP(http.StatusBadRequest, nil, []byte(`{"error":{"message":"`+safetyMsg+`","code":400}}`)),
			want: true,
		},
		{
			name: "moderation_blocked code",
			err:  &OpenAIImagesUpstreamError{StatusCode: http.StatusBadRequest, ErrorType: "image_generation_user_error", Code: "moderation_blocked", Message: "blocked"},
			want: true,
		},
		{
			name: "responses text fallback refusal",
			err:  openAIImagesTextFallbackErrorForText("I can't help with that because it violates our content policy."),
			want: true,
		},
		{
			name: "response.incomplete content_filter",
			err:  &OpenAIImagesUpstreamError{StatusCode: http.StatusBadRequest, ErrorType: "image_generation_user_error", Code: "response_incomplete", Message: "Upstream image generation incomplete: content_filter"},
			want: true,
		},
		{
			name: "invalid moderation parameter is a validation error",
			err:  openAIImagesUpstreamErrorFromHTTP(http.StatusBadRequest, nil, []byte(`{"error":{"message":"Invalid value: 'strict'. Supported values for moderation are: 'low' and 'auto'.","type":"invalid_request_error","param":"moderation","code":"invalid_value"}}`)),
			want: false,
		},
		{
			name: "plain invalid size 400",
			err:  openAIImagesUpstreamErrorFromHTTP(http.StatusBadRequest, nil, []byte(`{"error":{"message":"Invalid size","code":400}}`)),
			want: false,
		},
		{
			name: "safety wording on non-400 status",
			err:  &OpenAIImagesUpstreamError{StatusCode: http.StatusBadGateway, Message: safetyMsg},
			want: false,
		},
		{
			name: "azure: unrecognized moderation argument with null param",
			err:  openAIImagesUpstreamErrorFromHTTP(http.StatusBadRequest, nil, []byte(`{"error":{"message":"Unrecognized request argument supplied: moderation","type":"invalid_request_error","param":null,"code":null}}`)),
			want: false,
		},
		{
			name: "unknown moderation parameter without param field",
			err:  openAIImagesUpstreamErrorFromHTTP(http.StatusBadRequest, nil, []byte(`{"error":{"message":"Unknown parameter: 'moderation'."}}`)),
			want: false,
		},
		{
			name: "error passthrough rewrite drops param and code",
			err:  &OpenAIImagesUpstreamError{StatusCode: http.StatusBadRequest, ErrorType: "upstream_error", Message: "Invalid moderation setting for this model"},
			want: false,
		},
		{
			name: "azure content filter with param prompt",
			err:  openAIImagesUpstreamErrorFromHTTP(http.StatusBadRequest, nil, []byte(`{"error":{"message":"The response was filtered due to the prompt triggering Azure OpenAI's content management policy.","type":null,"param":"prompt","code":"content_filter"}}`)),
			want: true,
		},
		{
			name: "azure contentFilter code",
			err:  openAIImagesUpstreamErrorFromHTTP(http.StatusBadRequest, nil, []byte(`{"error":{"code":"contentFilter","message":"Your task failed as a result of our safety system."}}`)),
			want: true,
		},
		{
			name: "response.incomplete moderation reason",
			err:  openAIImagesIncompleteUpstreamError(gjson.Parse(`{"id":"resp_1","incomplete_details":{"reason":"moderation"}}`)),
			want: true,
		},
		{
			name: "response.incomplete max_output_tokens is retryable, not safety",
			err:  openAIImagesIncompleteUpstreamError(gjson.Parse(`{"id":"resp_1","incomplete_details":{"reason":"max_output_tokens"}}`)),
			want: false,
		},
		{
			name: "safety wording with param set is excluded on the message path",
			err:  &OpenAIImagesUpstreamError{StatusCode: http.StatusBadRequest, Param: "size", Message: "content policy for size values"},
			want: false,
		},
		{
			name: "text fallback capability failure",
			err:  openAIImagesTextFallbackErrorForText("Here is a description of the picture instead."),
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, IsOpenAIImagesSafetyRefusal(tt.err))
		})
	}
}
