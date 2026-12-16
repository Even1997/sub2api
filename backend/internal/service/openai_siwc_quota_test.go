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

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const siwcTestError = `{"type":"invalid_request_error","param":null,"code":"subscription_sharing_usage_limit_exceeded","message":"The ChatGPT user has reached their Subscription Sharing usage limit. Ask the user to try again after their usage limit resets or use an API key instead."}`

func TestSIWCQuotaFailover(t *testing.T) {
	for _, path := range []string{"stream", "first-response", "json", "after-output", "http400", "http429", "bare-error"} {
		t.Run(path, func(t *testing.T) {
			setStreamFirstResponseForTest(t, path == "first-response")
			repo := &rateLimitAccountRepoStub{}
			reset := time.Now().Add(2 * time.Hour).Truncate(time.Second)
			svc := &OpenAIGatewayService{cfg: &config.Config{}, accountRepo: repo}
			a := &Account{ID: 42, Type: AccountTypeOAuth, Platform: PlatformOpenAI, Status: StatusActive, Schedulable: true, Extra: map[string]any{OpenAISIWCEnabledKey: true, "codex_5h_reset_at": reset.Format(time.RFC3339)}}
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
			stream := "data: " + `{"type":"response.created","response":{"id":"resp_1"}}` + "\n\n"
			if path == "after-output" {
				stream += "data: " + `{"type":"response.output_text.delta","delta":"started"}` + "\n\n"
			}
			if path == "bare-error" {
				stream += "data: " + `{"type":"error","error":` + siwcTestError + "}\n\n"
			} else {
				stream += "data: " + `{"type":"response.failed","response":{"status":"failed","error":` + siwcTestError + "}}\n\n"
			}
			resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(stream))}
			var err error
			switch path {
			case "json":
				_, err = svc.handlePassthroughSSEToJSON(resp, c, a, []byte(stream), "gpt-5", "gpt-5")
			case "http400", "http429":
				resp.StatusCode = 400
				body := []byte(`{"error":` + siwcTestError + "}")
				if path == "http429" {
					resp.StatusCode = 429
					resp.Header.Set("Retry-After", "83")
					body = []byte(`{"error":{"type":"rate_limit_exceeded"}}`)
				}
				require.True(t, shouldFailoverOpenAIPassthroughResponse(a, resp.StatusCode, body))
				err = svc.handleFailoverErrorResponsePassthrough(t.Context(), resp, c, a, nil, body)
			default:
				_, err = svc.handleStreamingResponsePassthrough(t.Context(), resp, c, a, time.Now(), "gpt-5", "gpt-5")
			}
			var fail *UpstreamFailoverError
			if path == "after-output" {
				require.Error(t, err)
				require.NotErrorAs(t, err, &fail)
				require.Contains(t, w.Body.String(), "started")
			} else {
				require.ErrorAs(t, err, &fail)
				require.Equal(t, 429, fail.StatusCode)
				require.True(t, fail.ShouldRetryNextAccount())
				require.False(t, fail.RetryableOnSameAccount)
				require.Zero(t, fail.SameAccountRetryDeadline)
				require.False(t, c.Writer.Written())
			}
			require.Equal(t, 1, repo.rateLimitedCalls)
			require.Zero(t, repo.setErrorCalls+repo.updateCredentialsCalls+repo.tempCalls)
			if path == "http429" {
				require.WithinDuration(t, time.Now().Add(83*time.Second), repo.lastRateLimitedAt, 2*time.Second)
			} else {
				require.Equal(t, reset.Unix(), repo.lastRateLimitedAt.Unix())
			}
			require.True(t, svc.isOpenAIAccountRuntimeBlocked(a))
			a.RateLimitResetAt = &repo.lastRateLimitedAt
			a.Extra[OpenAISIWCEnabledKey] = false
			require.False(t, a.IsSchedulable())
			expired := time.Now().Add(-time.Second)
			a.RateLimitResetAt = &expired
			require.True(t, a.IsSchedulable())
		})
	}
}

type siwcSchedulingRepo struct{ stubOpenAIAccountRepo }

func (r *siwcSchedulingRepo) SetRateLimitedIfLater(ctx context.Context, id int64, until time.Time) error {
	a, err := r.GetByID(ctx, id)
	if err == nil {
		a.RateLimitResetAt = &until
	}
	return err
}

func TestSIWCQuotaSkipsTwoExhaustedAccountsAcrossRequests(t *testing.T) {
	repo := &siwcSchedulingRepo{}
	for id := 1; id <= 3; id++ {
		repo.accounts = append(repo.accounts, Account{ID: int64(id), Priority: id, Concurrency: 1, Status: StatusActive, Schedulable: true, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Extra: map[string]any{OpenAISIWCEnabledKey: true}})
	}
	svc := &OpenAIGatewayService{accountRepo: repo}
	group := int64(1)
	excluded := map[int64]struct{}{}
	for _, want := range []int64{1, 2, 3, 3} {
		sel, err := svc.SelectAccountWithLoadAwareness(t.Context(), &group, "", "gpt-5.2", excluded)
		require.NoError(t, err)
		require.Equal(t, want, sel.Account.ID)
		if sel.ReleaseFunc != nil {
			sel.ReleaseFunc()
		}
		if want == 3 {
			excluded = nil
			svc = &OpenAIGatewayService{accountRepo: repo}
			continue
		}
		body := []byte(`{"type":"response.failed","response":{"error":` + siwcTestError + "}}")
		fail := svc.newOpenAIStreamFailoverError(nil, sel.Account, true, "", body, "")
		require.False(t, fail.RetryableOnSameAccount)
		require.True(t, fail.ShouldRetryNextAccount())
		excluded[want] = struct{}{}
		require.False(t, svc.ShouldStopOpenAIOAuth429Failover(sel.Account, fail.StatusCode, len(excluded), nil))
		require.WithinDuration(t, time.Now().Add(5*time.Hour), *repo.accounts[want-1].RateLimitResetAt, time.Second)
	}
}

func TestSIWCQuotaIgnoresUnrelatedErrors(t *testing.T) {
	repo := &rateLimitAccountRepoStub{}
	svc := &OpenAIGatewayService{accountRepo: repo}
	a := &Account{ID: 42, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Extra: map[string]any{OpenAISIWCEnabledKey: true}}
	body := []byte(`{"error":{"type":"invalid_request_error","message":"subscription_sharing_usage_limit_exceeded"},"input":{"code":"subscription_sharing_usage_limit_exceeded"}}`)
	require.False(t, shouldFailoverOpenAIPassthroughResponse(a, 400, body))
	for _, status := range []int{400, 401, 403, 500} {
		require.False(t, svc.handleOpenAIAccountUpstreamError(t.Context(), a, status, nil, body))
	}
	require.Zero(t, repo.updateExtraCalls+repo.rateLimitedCalls+repo.setErrorCalls+repo.updateCredentialsCalls)
}
