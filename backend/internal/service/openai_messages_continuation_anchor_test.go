package service

import (
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// 上游把续接锚点弄丢时的措辞各家不一样，只要认出来就必须走「丢弃续接、带全量
// 上下文重试一次」，否则 400 会直接抛给客户，而且绑定不清会让这个会话之后
// 每一轮都继续撞同一个坏锚点。
func TestIsOpenAICompatPreviousResponseNotFound_RecognizesUnavailableWording(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		// Compatible relay wording.
		"unavailable for continuation": "The previous response is unavailable for continuation. Resend the complete conversation context.",
		"buffer phrasing":              "previous response is no longer available",
		"expired":                      "the previous response has expired",
		"not found":                    "previous response not found",
		"cannot be found":              "the previous response cannot be found",
		"does not exist":               "the previous response does not exist",
		"native code":                  "previous_response_not_found",
	}

	for name, msg := range cases {
		t.Run(name, func(t *testing.T) {
			require.True(t,
				isOpenAICompatPreviousResponseNotFound(http.StatusBadRequest, msg, nil),
				"must be treated as a lost continuation anchor: %s", msg)
		})
	}
}

// 同样的话写在 error.message 里（上游把整个 body 包了一层）也要能认出来。
func TestIsOpenAICompatPreviousResponseNotFound_ReadsErrorEnvelope(t *testing.T) {
	t.Parallel()

	body := []byte(`{"error":{"type":"invalid_request_error","message":"The previous response is unavailable for continuation. Resend the complete conversation context."}}`)
	require.True(t, isOpenAICompatPreviousResponseNotFound(http.StatusBadRequest, "", body))
}

// 放宽措辞识别不能变成「所有提到 previous 的 400 都重试」。
func TestIsOpenAICompatPreviousResponseNotFound_StaysNarrow(t *testing.T) {
	t.Parallel()

	messages := []string{
		"previous_response_id is not available for this project",
		"permission is not available for this user",
		"the model is unavailable for this user",
		"the previous message is too long",
		"prompt contained previous response is missing.",
		"the task previous_response_not_found failed",
		"previous turn was rate limited",
		"too many previous responses in this conversation",
	}

	for _, msg := range messages {
		t.Run(msg, func(t *testing.T) {
			require.False(t, isOpenAICompatPreviousResponseNotFound(http.StatusBadRequest, msg, nil), msg)
		})
	}

	// 非 400/404 一律不认，避免把 5xx 或鉴权失败当成锚点失效去重发。
	require.False(t, isOpenAICompatPreviousResponseNotFound(http.StatusForbidden, "The previous response is unavailable for continuation.", nil))
	require.False(t, isOpenAICompatPreviousResponseNotFound(http.StatusInternalServerError, "The previous response is unavailable for continuation.", nil))
}

func isOpenAICompatPreviousResponseNotFound(status int, msg string, body []byte) bool {
	recover, _ := classifyContinuationError(status, msg, body)
	return recover
}

func isOpenAICompatPreviousResponseUnsupported(status int, msg string, body []byte) bool {
	_, disable := classifyContinuationError(status, msg, body)
	return disable
}

func TestLateContinuationFailurePreservesNewBinding(t *testing.T) {
	svc := &OpenAIGatewayService{}
	account := &Account{ID: 1}
	for _, disable := range []bool{false, true} {
		svc.bindOpenAICompatSessionResponseID(t.Context(), nil, account, "session", "new")
		svc.invalidateOpenAICompatSessionResponse(nil, account, "session", "old", disable)
		require.Equal(t, "new", svc.getOpenAICompatSessionResponseID(t.Context(), nil, account, "session"))
	}
}

func TestConcurrentContinuationFieldsPreserved(t *testing.T) {
	svc := &OpenAIGatewayService{}
	account := &Account{ID: 1}
	for i := 0; i < 100; i++ {
		key := strconv.Itoa(i)
		start, done := make(chan struct{}), make(chan struct{})
		go func() {
			<-start
			svc.bindOpenAICompatSessionTurnState(t.Context(), nil, account, key, "state")
			close(done)
		}()
		close(start)
		svc.bindOpenAICompatSessionResponseID(t.Context(), nil, account, key, "id")
		<-done
		require.Equal(t, "id", svc.getOpenAICompatSessionResponseID(t.Context(), nil, account, key))
		require.Equal(t, "state", svc.getOpenAICompatSessionTurnState(t.Context(), nil, account, key))
	}
}

func BenchmarkClassifyContinuationError(b *testing.B) {
	for _, tc := range []struct{ name, msg string }{
		{"lost", "previous response not found"},
		{"unrelated_31KiB", strings.Repeat("x", 31<<10)},
		{"oversize", strings.Repeat("x", 33<<10)},
	} {
		body := []byte(`{"error":{"message":"` + tc.msg + `"}}`)
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				classifyContinuationError(http.StatusBadRequest, "", body)
			}
		})
	}
}

func TestCompatDigestLongestPrefixAndNamespace(t *testing.T) {
	svc := &OpenAIGatewayService{}
	account := &Account{ID: 7}
	svc.bindOpenAICompatAnthropicDigestPromptCacheKey(account, 8, "u:a", "root", "")
	svc.bindOpenAICompatAnthropicDigestPromptCacheKey(account, 8, "u:a-a:b", "branch", "")
	for _, tail := range []string{"", "-u:c", "-u:c-a:d-u:e-a:f"} {
		key, prefix := svc.findOpenAICompatAnthropicDigestPromptCacheKey(account, 8, "u:a-a:b"+tail)
		require.Equal(t, "branch", key)
		require.Equal(t, "u:a-a:b", prefix)
	}
	key, _ := svc.findOpenAICompatAnthropicDigestPromptCacheKey(account, 9, "u:a-a:b")
	require.Empty(t, key)
}

func BenchmarkCompatDigestLongMiss(b *testing.B) {
	svc := &OpenAIGatewayService{}
	account := &Account{ID: 1}
	svc.bindOpenAICompatAnthropicDigestPromptCacheKey(account, 2, "u:other", "other", "")
	for _, turns := range []int{128, 2048} {
		chain := strings.Repeat("u:abcdefgh123456-", turns) + "u:last"
		b.Run(strconv.Itoa(turns), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				svc.findOpenAICompatAnthropicDigestPromptCacheKey(account, 2, chain)
			}
		})
	}
}

func TestCompatBindingCapacity(t *testing.T) {
	svc := &OpenAIGatewayService{}
	a := &Account{ID: 12}
	for i := 0; i < compatBindingLimit+100; i++ {
		key := strconv.Itoa(i)
		svc.bindOpenAICompatSessionResponseID(t.Context(), nil, a, key, "r")
		svc.bindOpenAICompatAnthropicDigestPromptCacheKey(a, 3, key, "p", "")
	}
	require.Len(t, svc.openaiCompatSessionResponses, compatBindingLimit)
	require.Len(t, svc.openaiCompatAnthropicDigestSessions, compatBindingLimit)
}
