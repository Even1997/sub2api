package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const openAIOAuthWSSSEAccelerationReason = "oauth_http_sse_acceleration"
const openAIWSSSEQuotaRejectedReason = "oauth_ws_quota_rejected"

const openAINamespaceSearchHTTPReason = "oauth_namespace_search_history_requires_http"

// IsOpenAIOAuthWSSSEAccelerationEnabled is deliberately opt-in and limited to
// ordinary OAuth accounts. Other credentials and adapters keep their transport.
func (a *Account) IsOpenAIOAuthWSSSEAccelerationEnabled() bool {
	if a == nil || a.Platform != PlatformOpenAI || a.Type != AccountTypeOAuth ||
		a.IsShadow() || a.IsOpenAIAgentIdentity() || a.IsOpenAIPersonalAccessToken() {
		return false
	}
	enabled, _ := a.Extra["openai_oauth_ws_sse_acceleration"].(bool)
	return enabled
}

// resolveOpenAIHTTPWSSSEDecision preserves the existing account/global WS gates.
// Keep passthrough and HTTP-only plugin bindings on their original transport.
func (s *OpenAIGatewayService) resolveOpenAIHTTPWSSSEDecision(
	c *gin.Context, account *Account, body []byte, decision OpenAIWSProtocolDecision,
) OpenAIWSProtocolDecision {
	clientTransport := GetOpenAIClientTransport(c)
	route := s.pluginManager.openAIOAuthRoute(account)
	if clientTransport == OpenAIClientTransportHTTP &&
		decision.Transport == OpenAIUpstreamTransportResponsesWebsocketV2 &&
		account.IsOpenAIOAuthWSSSEAccelerationEnabled() && !account.IsOpenAIPassthroughEnabled() &&
		c.Request != nil && c.Request.Method == http.MethodPost &&
		strings.HasSuffix(strings.TrimRight(c.Request.URL.Path, "/"), "/responses") &&
		!isOpenAICompatMessagesBridgeBody(body) &&
		gjson.GetBytes(body, "stream").Type == gjson.True &&
		strings.TrimSpace(gjson.GetBytes(body, "previous_response_id").String()) == "" &&
		!s.pluginRequiresHTTP(account, body, route) {
		// Decide before the WS transform can inject search and manufacture an
		// unsupported namespace allowlist. Only bypass optional HTTP acceleration;
		// native WS clients and explicit session anchors retain their contracts.
		if openAIRequestHasWebSearchHistory(body) {
			var request map[string]any
			if decodeOpenAIJSONUseNumber(body, &request) == nil {
				if preserveOpenAIHTTPNamespaceSearchHistory(request) {
					return openAIWSHTTPDecision(openAINamespaceSearchHTTPReason)
				}
			}
		}
		if route != nil {
			decision.desktop = desktopWSBinding{s.pluginManager, route}
		}
		decision.Reason = openAIOAuthWSSSEAccelerationReason
		return decision
	}
	return resolveOpenAIWSDecisionByClientTransport(decision, clientTransport)
}

// A self-contained text conversation can include earlier assistant turns.
// Check both the original request and the account projection, since conversion
// may strip a provider reference or an unsupported history item.
func openAIWSSSEQuotaReplayable(ctx context.Context, body []byte) bool {
	return openAIWSSSEQuotaUnbound(ctx, body) && openAIWSQuotaText(body) && openAI409HasReadableIntent(body)
}

func openAIWSSSEQuotaUnbound(ctx context.Context, body []byte) bool {
	return ctx != nil && ctx.Err() == nil && !isControlledExperiment(ctx) && codexWSAnchorFromContext(ctx) == nil &&
		!openAIAgentRecoveryBound(ctx) && !OpenAIAgentRecoveryNoReplay(ctx) && OpenAIWSAgentRecoveryCanRetry(ctx) &&
		len(body) <= openAIWSLocalHistoryLimit && openAIEncryptedJSONUnambiguous(body) && !openAI409HasProviderState(body) &&
		!gjson.GetBytes(body, "conversation_id").Exists() && !gjson.GetBytes(body, "messages").Exists() && !gjson.GetBytes(body, "prompt").Exists()
}

func (e *UpstreamFailoverError) NeedsOpenAIWSQuotaHistory() bool {
	return e != nil && e.wsQuotaHistory && !e.ShouldRetryNextAccount() && e.IsAccountQuotaExhausted() && !e.RetryableOnSameAccount
}

// The original attempt stays non-retryable. Only the authenticated handler
// can supply the unmodified client history, never the provider projection.
func (s *OpenAIGatewayService) RebuildOpenAIWSQuotaHistory(ctx context.Context, c *gin.Context, body []byte, session, model string, failure *UpstreamFailoverError) (context.Context, []byte, bool) {
	if !failure.NeedsOpenAIWSQuotaHistory() {
		return ctx, body, false
	}
	reason := "policy"
	defer func() {
		if reason != "" {
			logOpenAIWSModeInfo("quota_switch_skipped transport=sse reason=%s", reason)
		}
	}()
	r := openAIAgentRecoveryFromContext(ctx)
	if r == nil || !s.cfg.OpenAIWSClientHistoryRecoveryEnabled() || s.settingService == nil ||
		!s.settingService.IsOpenAI409OmitEncryptedHistoryEnabled(ctx) || !s.settingService.openAIWSContinuityPolicy(ctx).HTTPRecovery {
		return ctx, body, false
	}
	reason = "scope"
	if !openAIWSSSEQuotaUnbound(ctx, body) || c == nil || c.Request == nil || c.Writer == nil || c.Writer.Written() ||
		!openAIWSContinuityFrame(body) || session == "" || model == "" || r.keyID <= 0 || r.userID <= 0 ||
		r.keyID != getAPIKeyIDFromContext(c) || r.userID != openAIReadableRecoveryUser(c, r.keyID) ||
		r.groupID != getOpenAIGroupIDFromContext(c) || r.session != session || r.model != model ||
		len(r.items) != 0 || r.disallowLearning || r.hasRepairReceipts() || r.historyRepair != nil || r.shadowObservation != nil ||
		r.toolProofStatus == openAIToolProofRejected || s.protectsAgentDispatch(c, body) {
		return ctx, body, false
	}
	clean, why := s.quotaHistoryWithCheckpoint(ctx, c, r, body)
	if why != "" {
		reason = why
		return ctx, body, false
	}
	next := WithRecoveredContextPrivacy(ctx)
	next = context.WithValue(next, openAIReadableShadowContextKey{}, (*openAIReadableShadowObservation)(nil))
	next = context.WithValue(next, openAIGuardianParentAffinityContextKey{}, openAIGuardianParentAffinity{})
	next = WithOpenAIEncryptedReasoningAffinity(next, clean)
	next = s.WithOpenAIAgentMessageRecovery(next, c, clean, session, model)
	recovered := openAIAgentRecoveryFromContext(next)
	if recovered == nil || openAIAgentRecoveryBound(next) || recovered.toolResult || recovered.disallowLearning || next.Err() != nil {
		reason = "recheck"
		return ctx, body, false
	}
	recovered.omittedHistory = true
	recovered.inputDigest, recovered.replayControlsDigest = openAIAgentRecoveryInputDigest(clean), openAI409ControlsDigest(clean)
	recovered.controlFingerprints = openAI409FingerprintControls(clean)
	reason = ""
	return next, clean, true
}

// A failed handshake precedes response.create and can safely fall back to HTTP.
// A missing first event after writing the request is NOT proof it was unsent.
func canFallbackOpenAIWSSSEHandshake(ctx context.Context, c *gin.Context, err error) bool {
	if err == nil || ctx.Err() != nil || c == nil || c.Writer == nil || c.Writer.Written() {
		return false
	}
	var dialErr *openAIWSDialError
	if !errors.As(err, &dialErr) {
		return false
	}
	switch dialErr.StatusCode {
	case 0, http.StatusBadRequest, http.StatusNotFound, http.StatusMethodNotAllowed,
		http.StatusUpgradeRequired, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	default:
		// Authentication, permission and rate-limit failures keep their normal
		// error handling; changing transports must not circumvent them.
		return false
	}
}

// This error is produced locally before any response.create/prewarm write.
// Never infer replay safety from a peer close code or the absence of an event.
var errOpenAIWSSSEPayloadTooLarge = errors.New("HTTP SSE acceleration payload exceeds WS limit")

const openAIWSSSEMaxPayloadBytesDefault int64 = 15 * 1024 * 1024

func (s *OpenAIGatewayService) openAIWSSSEMaxPayloadBytes() int64 {
	if s == nil || s.cfg == nil || s.cfg.Gateway.OpenAIWS.SSEAccelerationMaxPayloadBytes <= 0 {
		return openAIWSSSEMaxPayloadBytesDefault
	}
	return s.cfg.Gateway.OpenAIWS.SSEAccelerationMaxPayloadBytes
}

// encodeOpenAIWSSSEPayload uses the same Encoder write-through pattern as
// wsjson.Write. The encoder's buffer is borrowed only until write returns: no
// second marshal, full-payload copy, retained buffer, or new shared pool/lock.
// Validate before invoking write, which may acquire a send quota. Optional
// prewarm waits stay outside the callback so they do not retain this buffer.
func encodeOpenAIWSSSEPayload(value any, maxBytes int64, write func([]byte) error) error {
	return json.NewEncoder(openAIWSSSEPayloadWriter(func(p []byte) (int, error) {
		if int64(len(p)) > maxBytes {
			return 0, errOpenAIWSSSEPayloadTooLarge
		}
		if err := write(p); err != nil {
			return 0, err
		}
		return len(p), nil
	})).Encode(value)
}

type openAIWSSSEPayloadWriter func([]byte) (int, error)

func (w openAIWSSSEPayloadWriter) Write(p []byte) (int, error) {
	return w(p)
}

func openAIWSSSEFallbackReason(ctx context.Context, c *gin.Context, err error) string {
	if err == nil || ctx.Err() != nil || c == nil || c.Writer == nil || c.Writer.Written() {
		return ""
	}
	switch {
	case errors.Is(err, errOpenAIWSSSEPayloadTooLarge):
		return "oauth_ws_sse_payload_too_large"
	case canFallbackOpenAIWSSSEHandshake(ctx, c, err):
		return "oauth_ws_sse_handshake_fallback"
	default:
		return ""
	}
}
