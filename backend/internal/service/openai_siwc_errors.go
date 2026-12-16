package service

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const siwcUsageLimitCode = "subscription_sharing_usage_limit_exceeded"

// Only structured errors qualify. A response can echo arbitrary instructions.
func isSIWCUsageLimit(body []byte) bool {
	return openAIStreamFailedEventErrorCode(body) == siwcUsageLimitCode ||
		(gjson.GetBytes(body, "type").String() == "error" && gjson.GetBytes(body, "code").String() == siwcUsageLimitCode)
}

func (s *OpenAIGatewayService) coolDownSIWC(ctx context.Context, a *Account, headers http.Header, body []byte) {
	if s == nil {
		return
	}
	now := time.Now()
	until := now.Add(openAIOAuth429FallbackCooldown)
	quota := isSIWCUsageLimit(body)
	detail := gjson.GetBytes(body, "response.error")
	if !detail.IsObject() {
		detail = gjson.GetBytes(body, "error")
	}
	if reset := time.Unix(detail.Get("resets_at").Int(), 0); reset.After(now) {
		until = reset
	} else if seconds := detail.Get("resets_in_seconds").Int(); seconds > 0 && seconds <= int64((7*24*time.Hour)/time.Second) {
		until = now.Add(time.Duration(seconds) * time.Second)
	} else if retry := parseRetryAfterResetTime(headers, now); retry != nil && retry.After(now) {
		until = *retry
	} else if quota {
		// Use the current shared 5h boundary, not five more hours on every hit.
		until = now.Add(5 * time.Hour)
		if reset, ok := openAICodexWindowResetAt(a.Extra, "5h"); ok && reset.After(now) && reset.Before(until) {
			until = reset
		}
	}
	s.BlockAccountScheduling(a, until, "429")
	if s.accountRepo == nil {
		return
	}
	stateCtx, cancel := openAIAccountStateContext(ctx)
	defer cancel()
	// Concurrent responses must not shorten an existing (e.g. weekly) limit.
	var err error
	if repo, ok := s.accountRepo.(interface {
		SetRateLimitedIfLater(context.Context, int64, time.Time) error
	}); ok {
		err = repo.SetRateLimitedIfLater(stateCtx, a.ID, until)
	} else {
		err = s.accountRepo.SetRateLimited(stateCtx, a.ID, until)
	}
	if err != nil {
		slog.Warn("siwc_cooldown_failed", "account_id", a.ID, "error", err)
	} else if quota {
		slog.Info("siwc_shared_quota_exhausted", "account_id", a.ID, "reset_at", until)
	}
}

const siwcNotEligibleCode = "subscription_sharing_user_not_eligible"
const siwcNotEligibleMessage = "ChatGPT plan usage is unavailable for the selected user, workspace, or policy. Review SIWC eligibility before trying again."

// Only inspect known error objects, never arbitrary nested strings or echoed
// request data. A 502 wrapper must retain structured evidence of the rejection.
func isSIWCEligibilityRejection(account *Account, status int, body []byte) bool {
	if !account.IsSIWCEnabled() || (status != http.StatusForbidden && status != http.StatusBadGateway) {
		return false
	}
	var payload struct {
		Error struct {
			Code          string `json:"code"`
			Type          string `json:"type"`
			Message       string `json:"message"`
			UpstreamError struct {
				Code string `json:"code"`
				Type string `json:"type"`
			} `json:"upstream_error"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &payload) != nil {
		return false
	}
	e := payload.Error
	if e.Code == siwcNotEligibleCode || e.Type == siwcNotEligibleCode || e.UpstreamError.Code == siwcNotEligibleCode || e.UpstreamError.Type == siwcNotEligibleCode {
		return true
	}
	// Legacy text is accepted only as a complete, unambiguous diagnostic in the
	// error message of a direct 403; it is never treated as evidence of risk flags.
	return status == http.StatusForbidden && strings.EqualFold(strings.TrimSpace(e.Message), "User is not eligible for subscription sharing.")
}

func writeSIWCEligibilityRejection(c *gin.Context, account *Account, resp *http.Response) error {
	MarkResponseCommitted(c)
	setOpsUpstreamError(c, resp.StatusCode, siwcNotEligibleCode, "")
	// Clear a previous attempt's optional detail, even when body logging is on.
	c.Set(OpsUpstreamErrorDetailKey, "")
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
		ProxyID: opsUpstreamProxyID(account), ProxyName: opsUpstreamProxyName(account),
		Platform: account.Platform, AccountID: account.ID, AccountName: account.Name,
		UpstreamStatusCode: resp.StatusCode, UpstreamRequestID: resp.Header.Get("x-request-id"),
		Passthrough: true, Kind: "siwc_eligibility", Message: siwcNotEligibleCode,
	})
	body, _ := json.Marshal(gin.H{"error": gin.H{"type": "upstream_error", "code": siwcNotEligibleCode, "message": siwcNotEligibleMessage}})
	if !writeOpenAICompactSSEBridge(c, http.StatusBadGateway, body) {
		writeOpenAIPassthroughErrorHeaders(c.Writer.Header(), nil)
		c.Data(http.StatusBadGateway, "application/json; charset=utf-8", body)
	}
	return errors.New("SIWC eligibility rejected: " + siwcNotEligibleCode)
}
