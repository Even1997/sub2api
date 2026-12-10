package service

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

type openAICompatSessionResponseBinding struct {
	ResponseID           string
	TurnState            string
	ContinuationDisabled bool
	ExpiresAt            time.Time
}

type openAICompatContinuationRecoveryKey struct{}

func openAICompatContinuationRecoveryTried(ctx context.Context) bool {
	tried, _ := ctx.Value(openAICompatContinuationRecoveryKey{}).(bool)
	return tried
}

func markOpenAICompatContinuationRecoveryTried(ctx context.Context) context.Context {
	return context.WithValue(ctx, openAICompatContinuationRecoveryKey{}, true)
}

func openAICompatContinuationEnabled(account *Account, model string) bool {
	if account == nil || account.Type != AccountTypeAPIKey {
		return false
	}
	return shouldAutoInjectPromptCacheKeyForCompat(model)
}

func trimAnthropicCompatResponsesInputToLatestTurn(req *apicompat.ResponsesRequest) {
	if req == nil || len(req.Input) == 0 {
		return
	}

	var items []apicompat.ResponsesInputItem
	if err := json.Unmarshal(req.Input, &items); err != nil || len(items) == 0 {
		return
	}

	start := latestAnthropicCompatResponsesInputTurnStart(items)
	trimmed := append([]apicompat.ResponsesInputItem(nil), items[start:]...)
	if len(trimmed) == len(items) {
		return
	}
	if input, err := json.Marshal(trimmed); err == nil {
		req.Input = input
	}
}

func latestAnthropicCompatResponsesInputTurnStart(items []apicompat.ResponsesInputItem) int {
	if len(items) == 0 {
		return 0
	}

	start := len(items) - 1
	last := items[start]
	switch {
	case last.Type == "function_call_output":
		for start > 0 && items[start-1].Type == "function_call_output" {
			start--
		}
	case last.Type == "message" && last.Role == "user":
		for start > 0 && items[start-1].Type == "function_call_output" {
			start--
		}
	default:
		return start
	}

	return expandAnthropicCompatResponsesInputToolCallStart(items, start)
}

func expandAnthropicCompatResponsesInputToolCallStart(items []apicompat.ResponsesInputItem, start int) int {
	if start < 0 || start >= len(items) {
		return start
	}

	needed := make(map[string]struct{})
	for i := start; i < len(items); i++ {
		if items[i].Type != "function_call_output" {
			continue
		}
		callID := strings.TrimSpace(items[i].CallID)
		if callID != "" {
			needed[callID] = struct{}{}
		}
	}
	if len(needed) == 0 {
		return start
	}

	expandedStart := start
	for i := start - 1; i >= 0 && len(needed) > 0; i-- {
		if items[i].Type != "function_call" {
			continue
		}
		callID := strings.TrimSpace(items[i].CallID)
		if _, ok := needed[callID]; !ok {
			continue
		}
		delete(needed, callID)
		expandedStart = i
	}
	return expandedStart
}

// Select one error envelope, including JSON encoded in its message. Code and
// message always come from that same envelope; context fields are never scanned.
func openAICompatContinuationError(upstreamMsg string, upstreamBody []byte) (code, message string) {
	body := strings.TrimSpace(string(upstreamBody))
	if body == "" {
		body = strings.TrimSpace(upstreamMsg)
	}
	for depth := 0; depth < 4; depth++ {
		if !gjson.Valid(body) {
			if strings.HasPrefix(body, "{") || strings.HasPrefix(body, "[") {
				return "", ""
			}
			return "", body
		}
		envelope := gjson.Parse(body)
		if envelope.Type == gjson.String {
			body = strings.TrimSpace(envelope.String())
			continue
		}
		if !envelope.IsObject() {
			return "", ""
		}
		if nested := envelope.Get("error"); nested.Exists() {
			if nested.Type == gjson.String {
				// Select only this error string. Encoded envelopes consume the
				// same depth budget and never inherit outer code/context fields.
				body = strings.TrimSpace(nested.String())
				continue
			}
			if !nested.IsObject() {
				return "", ""
			}
			envelope = nested
		}
		codeValue, messageValue := envelope.Get("code"), envelope.Get("message")
		if messageValue.Type == gjson.Null {
			messageValue = envelope.Get("detail")
		}
		if (codeValue.Type != gjson.Null && codeValue.Type != gjson.String) ||
			(messageValue.Type != gjson.Null && messageValue.Type != gjson.String) {
			return "", ""
		}
		code, message = strings.TrimSpace(codeValue.String()), strings.TrimSpace(messageValue.String())
		if !strings.HasPrefix(message, "{") && !strings.HasPrefix(message, "[") {
			return code, message
		}
		body = message
	}
	return "", ""
}

var openAICompatUnsupportedPreviousResponseParameter = regexp.MustCompile(`(?i)(?:^|[.;:!?\r\n]\s*)unsupported parameter:?\s*['"]?previous_response_id['"]?(?:$|[\s.,;:!?])`)
var openAICompatUnsupportedPreviousResponseMessage = regexp.MustCompile(`(?i)(?:^|[.;:!?\r\n]\s*)(?:the )?(?:parameter )?['"]?previous_response_id['"]? (?:is (?:not supported|only supported on responses websocket|not available for this user)|requires an openai api-key account for http requests)(?:$|[\s.,;:!?])`)

func classifyContinuationError(status int, upstreamMsg string, body []byte) (recover, disable bool) {
	if status != http.StatusBadRequest && status != http.StatusNotFound || len(body) > 32<<10 || len(upstreamMsg) > 32<<10 {
		return false, false
	}
	code, message := openAICompatContinuationError(upstreamMsg, body)
	lower := strings.ToLower(message)
	parameter := false
	if strings.Contains(lower, "previous_response_id") {
		parameter = openAICompatUnsupportedPreviousResponseParameter.MatchString(message)
		disable = status == http.StatusBadRequest && (parameter || openAICompatUnsupportedPreviousResponseMessage.MatchString(message))
	}
	return disable || parameter || strings.EqualFold(code, "previous_response_not_found") ||
		lower == "previous_response_not_found" || lower == "previous_response_id is not available for this user" ||
		previousResponseAnchorLost(lower), disable
}

// Match the subject of the provider error, not quoted text about another failure.
func previousResponseAnchorLost(lower string) bool {
	clause := strings.TrimPrefix(lower, "the ")
	clause, ok := strings.CutPrefix(clause, "previous response ")
	if !ok {
		return false
	}
	end := strings.IndexAny(clause, ".,;:!?\r\n")
	if end >= 0 {
		clause = clause[:end]
	}
	switch clause {
	case "not found", "is not found", "is unavailable", "is unavailable for continuation",
		"has expired", "is expired", "is no longer available", "cannot be found", "does not exist", "is missing":
		return true
	}
	return false
}

func openAICompatSessionResponseKey(c *gin.Context, account *Account, promptCacheKey string) string {
	key := strings.TrimSpace(promptCacheKey)
	if account == nil || key == "" {
		return ""
	}
	apiKeyID := int64(0)
	if c != nil {
		apiKeyID = getAPIKeyIDFromContext(c)
	}
	return strings.Join([]string{
		strconv.FormatInt(account.ID, 10),
		strconv.FormatInt(apiKeyID, 10),
		key,
	}, "\x00")
}

// Both maps are best-effort continuations; misses follow the normal no-anchor path.
const compatBindingLimit = 16384

func (s *OpenAIGatewayService) compatSessionBinding(c *gin.Context, account *Account, promptCacheKey string) openAICompatSessionResponseBinding {
	key := openAICompatSessionResponseKey(c, account, promptCacheKey)
	if s == nil || key == "" {
		return openAICompatSessionResponseBinding{}
	}
	s.compatResponseMu.Lock()
	defer s.compatResponseMu.Unlock()
	b := s.openaiCompatSessionResponses[key]
	if !b.ExpiresAt.IsZero() && !time.Now().Before(b.ExpiresAt) {
		delete(s.openaiCompatSessionResponses, key)
		return openAICompatSessionResponseBinding{}
	}
	return b
}

func (s *OpenAIGatewayService) getOpenAICompatSessionResponseID(_ context.Context, c *gin.Context, account *Account, promptCacheKey string) string {
	return s.compatSessionBinding(c, account, promptCacheKey).ResponseID
}

func (s *OpenAIGatewayService) bindOpenAICompatSessionResponseID(_ context.Context, c *gin.Context, account *Account, promptCacheKey, responseID string) {
	if s == nil {
		return
	}
	key := openAICompatSessionResponseKey(c, account, promptCacheKey)
	id := strings.TrimSpace(responseID)
	if key == "" || id == "" {
		return
	}
	s.bindOpenAICompatSessionFields(key, id, "")
}

// A late error must never invalidate a newer response from the same session.
func (s *OpenAIGatewayService) invalidateOpenAICompatSessionResponse(c *gin.Context, account *Account, promptCacheKey, failedID string, disable bool) {
	key := openAICompatSessionResponseKey(c, account, promptCacheKey)
	if key == "" || failedID == "" {
		return
	}
	s.compatResponseMu.Lock()
	defer s.compatResponseMu.Unlock()
	b := s.openaiCompatSessionResponses[key]
	if b.ResponseID != failedID {
		return
	}
	if !disable && b.TurnState == "" {
		delete(s.openaiCompatSessionResponses, key)
		return
	}
	b.ResponseID = ""
	b.ContinuationDisabled = disable
	b.ExpiresAt = time.Now().Add(s.openAIWSResponseStickyTTL())
	s.openaiCompatSessionResponses[key] = b
}

func (s *OpenAIGatewayService) isOpenAICompatSessionContinuationDisabled(_ context.Context, c *gin.Context, account *Account, key string) bool {
	return s.compatSessionBinding(c, account, key).ContinuationDisabled
}

func (s *OpenAIGatewayService) getOpenAICompatSessionTurnState(_ context.Context, c *gin.Context, account *Account, key string) string {
	return s.compatSessionBinding(c, account, key).TurnState
}

func (s *OpenAIGatewayService) bindOpenAICompatSessionTurnState(_ context.Context, c *gin.Context, account *Account, promptCacheKey, turnState string) {
	if s == nil {
		return
	}
	key := openAICompatSessionResponseKey(c, account, promptCacheKey)
	state := strings.TrimSpace(turnState)
	if key == "" || state == "" {
		return
	}
	s.bindOpenAICompatSessionFields(key, "", state)
}

// The response ID and turn state arrive at different stages. Preserve concurrent
// updates to the other field, including disabling an unsupported continuation.
func (s *OpenAIGatewayService) bindOpenAICompatSessionFields(key, responseID, turnState string) {
	s.compatResponseMu.Lock()
	defer s.compatResponseMu.Unlock()
	if s.openaiCompatSessionResponses == nil {
		s.openaiCompatSessionResponses = make(map[string]openAICompatSessionResponseBinding)
	}
	ensureBindingCapacity(s.openaiCompatSessionResponses, key, compatBindingLimit)
	now := time.Now()
	b := s.openaiCompatSessionResponses[key]
	if !b.ExpiresAt.IsZero() && !now.Before(b.ExpiresAt) {
		b = openAICompatSessionResponseBinding{}
	}
	if responseID != "" && !b.ContinuationDisabled {
		b.ResponseID = responseID
	}
	if turnState != "" {
		b.TurnState = turnState
	}
	b.ExpiresAt = now.Add(s.openAIWSResponseStickyTTL())
	s.openaiCompatSessionResponses[key] = b
}
