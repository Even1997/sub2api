package service

import (
	"net/http"
	"strings"

	"github.com/tidwall/gjson"
)

var upstreamModelNotFoundKeywords = []string{"model not found", "unknown model", "not found"}

func isUpstreamModelNotFoundError(statusCode int, body []byte) bool {
	if statusCode != http.StatusNotFound {
		return false
	}
	normalized := normalizeModelNotFoundBody(body)
	if normalized == "" || !strings.Contains(normalized, "model") {
		return false
	}
	return containsModelNotFoundKeyword(normalized)
}

func isModelNotFoundError(statusCode int, body []byte) bool {
	return isUpstreamModelNotFoundError(statusCode, body) || statusCode == http.StatusNotFound
}

// openAICodexPlanGatedModelPhrase matches the deterministic Codex 400 returned
// when a ChatGPT OAuth account's plan cannot serve the requested model, e.g.
// {"detail":"The 'gpt-5.6-sol' model is not supported when using Codex with a ChatGPT account."}
// The phrase is compared against the normalized body (lowercased, "_"/"-"
// folded to spaces), so it also matches the same message embedded in
// error.message-style payloads.
const openAICodexPlanGatedModelPhrase = "model is not supported when using codex"

// isOpenAICodexPlanGatedModelError reports whether the upstream response is the
// deterministic Codex rejection of a plan-gated model on a ChatGPT account.
// Unlike transient failures, retrying the same account cannot succeed until the
// account's plan changes, so callers should treat it like model-not-found and
// cool the (account, model) pair down instead of re-selecting the account.
func isOpenAICodexPlanGatedModelError(statusCode int, body []byte) bool {
	if statusCode != http.StatusBadRequest {
		return false
	}
	// A failed response can also contain user input and generated text.
	// Only trust the error itself when looking for a plan denial.
	if !gjson.ValidBytes(body) {
		raw := strings.TrimSpace(string(body))
		return !strings.HasPrefix(raw, "{") && !strings.HasPrefix(raw, "[") &&
			strings.Contains(normalizeModelNotFoundBody(body), openAICodexPlanGatedModelPhrase)
	}
	message := extractOpenAISSEErrorMessage(body)
	if !strings.Contains(normalizeModelNotFoundBody([]byte(message)), openAICodexPlanGatedModelPhrase) {
		return false
	}
	switch firstNonEmpty(openAIStreamFailedEventErrorCode(body), strings.ToLower(gjson.GetBytes(body, "code").Str)) {
	case "", "model_not_found", "model_not_supported", "unsupported_model", "invalid_request_error":
	default:
		return false
	}
	for _, key := range []string{"response.error.status_code", "response.error.status", "error.status_code", "error.status", "status_code", "status"} {
		if status := gjson.GetBytes(body, key).Int(); status >= 400 && status != http.StatusBadRequest {
			return false
		}
	}
	hit, _, _ := detectOpenAICyberPolicy(body)
	return !hit && !IsUpstreamContextRejection(statusCode, body)
}

// Codex may send the same HTTP 400 as an error or response.failed frame
// without a status. A generic invalid_request or model_not_found is insufficient.
func isCodexPlanGatedEvent(account *Account, payload []byte) bool {
	return isOpenAIOAuthAccount(account) && isOpenAICodexPlanGatedModelError(http.StatusBadRequest, payload)
}

func containsModelNotFoundKeyword(normalizedBody string) bool {
	if normalizedBody == "" {
		return false
	}
	for _, keyword := range upstreamModelNotFoundKeywords {
		if strings.Contains(normalizedBody, keyword) {
			return true
		}
	}
	return false
}

func normalizeModelNotFoundBody(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	normalized := strings.ToLower(string(body))
	normalized = strings.NewReplacer("_", " ", "-", " ", "\n", " ", "\r", " ", "\t", " ").Replace(normalized)
	return strings.Join(strings.Fields(normalized), " ")
}
