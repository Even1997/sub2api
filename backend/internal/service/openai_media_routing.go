package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/jsonfast"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// The provider may expose client video reads without hosted reads, or return
// video frames while rejecting audio. Learn only the capability it rejected.
type openAIMediaCapability uint8

const (
	mediaAudio openAIMediaCapability = 1 << iota
	mediaClientVideo
	mediaHostedVideo
	mediaSoundtrack
)

var ErrOpenAIMediaUnavailable = errors.New("no eligible media route")

const OpenAIMediaUnsupportedReason GatewayFailureReason = "openai_media_unsupported"
const mediaCapabilityTTL = 15 * time.Minute

type mediaRouteKey struct{}
type mediaRoute struct {
	replayable bool
	required   openAIMediaCapability
	cache      *openAIMediaCapabilityCache
	skipped    atomic.Bool
}
type openAIMediaCapabilityCache struct {
	mu    sync.RWMutex
	until map[string]time.Time
}

func mediaCacheKey(a *Account, model string, cap openAIMediaCapability) string {
	return fmt.Sprintf("%d/%s/%d/%s", a.ID, a.AuthConnectionID, cap, model)
}

func (c *openAIMediaCapabilityCache) remember(a *Account, model string, cap openAIMediaCapability) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.until == nil {
		c.until = make(map[string]time.Time)
	}
	key := mediaCacheKey(a, model, cap)
	ensureBindingCapacity(c.until, key, 4096)
	c.until[key] = time.Now().Add(mediaCapabilityTTL)
}

func (s *OpenAIGatewayService) WithOpenAIMediaRequest(ctx context.Context, body []byte) context.Context {
	required := openAIMediaRequirements(body)
	if s == nil || ctx == nil || (required == 0 && ctx.Value(mediaRouteKey{}) == nil) {
		return ctx
	}
	route := &mediaRoute{required: required, cache: &s.mediaCapabilities}
	if required != 0 {
		route.replayable = openAIMediaInitialInputCanReplay(ctx, body)
	}
	return context.WithValue(ctx, mediaRouteKey{}, route)
}

func mediaRouteAllows(ctx context.Context, a *Account, model string) bool {
	if ctx != nil {
		if bound, ok := ctx.Value(openAIMediaBindingKey{}).(openAIMediaFileBinding); ok && !bound.matches(a) {
			return false
		}
	}
	if ctx == nil || a == nil || !a.IsOpenAI() {
		return true
	}
	route, _ := ctx.Value(mediaRouteKey{}).(*mediaRoute)
	if route == nil || route.required == 0 {
		return true
	}
	model = canonicalOpenAIAccountSchedulingModel(a, model)
	return route.allows(a, model)
}

func (route *mediaRoute) allows(a *Account, model string) bool {
	if route == nil || route.required == 0 || !route.replayable {
		return true
	}
	// SIWC validates its hosted-tool list locally before sending.
	if a.IsSIWCEnabled() && route.required&(mediaClientVideo|mediaHostedVideo) != 0 {
		route.skipped.Store(true)
		return false
	}
	// A managed parent can select another connection.
	if a.HasManagedOpenAIConnections() && a.AuthConnectionID == "" {
		return true
	}
	route.cache.mu.RLock()
	defer route.cache.mu.RUnlock()
	if len(route.cache.until) == 0 {
		return true
	}
	for cap := mediaAudio; cap <= mediaSoundtrack; cap <<= 1 {
		if route.required&cap == 0 {
			continue
		}
		if time.Now().Before(route.cache.until[mediaCacheKey(a, model, cap)]) {
			route.skipped.Store(true)
			return false
		}
	}
	return true
}

func openAIMediaRouteExcluded(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	r, _ := ctx.Value(mediaRouteKey{}).(*mediaRoute)
	return r != nil && r.skipped.Load()
}

func openAIMediaRequirements(body []byte) openAIMediaCapability {
	if !bytes.Contains(body, []byte("video_")) && !bytes.Contains(body, []byte("input_audio")) && !jsonfast.HasASCIIIdentUnicodeEscape(body) {
		return 0
	}
	root := parseRawJSONView(body)
	var required openAIMediaCapability
	visit := func(item gjson.Result) {
		switch item.Get("type").String() {
		case "input_audio":
			required |= mediaAudio
		case "video_read", "input_video_reference", "video_metadata_call", "video_metadata_call_output", "video_read_call", "video_read_call_output":
			if item.Get("execution").String() == "server" || item.Get("file_id").Str != "" {
				required |= mediaHostedVideo
			} else {
				required |= mediaClientVideo
			}
			if item.Get("type").Str == "video_read_call_output" && item.Get("output.audio.audio_url").Str != "" {
				required |= mediaSoundtrack
			}
		}
	}
	eachFilePart(root.Get("tools"), visit)
	for _, field := range []string{"input", "messages"} {
		eachFilePart(root.Get(field), func(item gjson.Result) {
			visit(item)
			eachFilePart(item.Get("content"), visit)
			eachFilePart(item.Get("output"), visit)
		})
	}
	return required
}

func mediaRejection(status int, payload []byte, required openAIMediaCapability) openAIMediaCapability {
	if status != http.StatusBadRequest || required == 0 || !openAIEncryptedJSONUnambiguous(payload) {
		return 0
	}
	// A terminal rejection may already contain chargeable work or output.
	for _, path := range []string{"usage", "response.usage", "output", "response.output", "choices", "response.choices"} {
		if field := gjson.GetBytes(payload, path); field.Exists() && field.Type != gjson.Null && (!field.IsArray() || field.Get("0").Exists()) {
			return 0
		}
	}
	for _, path := range []string{"status_code", "response.status_code", "error.status", "error.status_code", "response.error.status", "response.error.status_code"} {
		if field := gjson.GetBytes(payload, path); field.Exists() && field.String() != "400" {
			return 0
		}
	}
	for _, path := range []string{"status", "response.status"} {
		if field := gjson.GetBytes(payload, path); field.Exists() && field.Str != "failed" && field.Str != "error" && field.String() != "400" {
			return 0
		}
	}
	e, nested := gjson.GetBytes(payload, "error"), gjson.GetBytes(payload, "response.error")
	if e.Type != gjson.Null && nested.Type != gjson.Null {
		return 0
	}
	if e.Type == gjson.Null {
		e = nested
	}
	if e.Type != gjson.Null && !e.IsObject() {
		return 0
	}
	switch e.Get("code").Str {
	case "", "invalid_request_error", "unsupported_value", "unsupported_tool", "unsupported_tool_type", "unsupported_content_type":
	case "invalid_value":
		// Codex may reject a valid input_audio part using the same generic code
		// as a malformed recording. Only learn the explicit model-level refusal.
		if e.Get("type").Str != "invalid_request_error" || e.Get("param").Str != "input" ||
			!strings.EqualFold(strings.TrimSuffix(strings.TrimSpace(e.Get("message").Str), "."), "Audio input is not supported by this model") {
			return 0
		}
		return required & mediaAudio
	default:
		return 0
	}
	kind := e.Get("type").Str
	if kind != "" && kind != "invalid_request_error" {
		return 0
	}
	msg := e.Get("message").Str
	if msg == "" {
		msg = gjson.GetBytes(payload, "detail").Str
	}
	switch strings.TrimSuffix(strings.ToLower(strings.TrimSpace(msg)), ".") {
	case "unsupported tool type: video_read", "this route does not support video_read":
		video := required & (mediaClientVideo | mediaHostedVideo)
		if video == mediaClientVideo || video == mediaHostedVideo {
			return video
		}
	case "unsupported content type: input_audio", "this route does not support input_audio":
		return required & mediaAudio
	case "user subscription sharing supports text, image, and file input. remove unsupported content or use an api key instead":
		if required == mediaAudio {
			return mediaAudio
		}
	case "this route does not support video audio", "video audio is not supported":
		return required & mediaSoundtrack
	}
	return 0
}

func (s *OpenAIGatewayService) mediaFailover(ctx context.Context, c *gin.Context, a *Account, model string, cap openAIMediaCapability, status int, headers http.Header, retry bool) *UpstreamFailoverError {
	s.mediaCapabilities.remember(a, model, cap)
	names := map[openAIMediaCapability]string{mediaAudio: "input_audio", mediaClientVideo: "client video_read", mediaHostedVideo: "server video_read", mediaSoundtrack: "video audio"}
	msg := "The upstream route does not support " + names[cap]
	action := NextAccountStop
	if retry && !openAIAgentRecoveryPreservesHistory(ctx) && !isControlledExperiment(ctx) && !OpenAIAgentRecoveryNoReplay(ctx) && ctx.Err() == nil {
		action = NextAccountRetry
	}
	kind := "http_error"
	if action == NextAccountRetry {
		kind = "failover"
	}
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{AccountID: a.ID, AccountName: a.Name, Platform: a.Platform, UpstreamStatusCode: status, UpstreamRequestID: headers.Get("x-request-id"), Kind: kind, Reason: string(OpenAIMediaUnsupportedReason), Message: msg})
	return &UpstreamFailoverError{Stage: GatewayFailureStageInference, SuppressScheduleFailure: true, Reason: OpenAIMediaUnsupportedReason, Scope: GatewayFailureScopeRequest, NextAccountAction: action, StatusCode: status, ClientStatusCode: http.StatusBadRequest, ClientMessage: msg, ResponseHeaders: headers}
}

// Stream transports carry a terminal error inside an otherwise successful HTTP
// response. A failure after output/usage cannot be replayed.
func mediaStreamHasUsage(usage *OpenAIUsage) bool {
	return openAIUsageHasTokens(usage) || (usage != nil && (usage.ImageCacheReadTokens > 0 ||
		usage.CacheCreation30mInputTokens > 0 || usage.CacheCreation12hInputTokens > 0))
}

// A generic failure wrapper must not bypass the media replay guards after
// an upstream has already started producing output or charging the request.
func mediaStreamReplayBlocked(ctx context.Context, usage *OpenAIUsage, semanticOutput bool) bool {
	route, _ := ctx.Value(mediaRouteKey{}).(*mediaRoute)
	return route != nil && route.required != 0 && (!route.replayable || semanticOutput || mediaStreamHasUsage(usage))
}

// Some relays wrap a specific error in a second, generic failure event.
// Prefer the terminal in all other cases, especially explicit capacity errors.
// The caller must have checked for committed output and usage on both events.
func mediaFailurePayload(terminal, previous []byte) []byte {
	if len(previous) != 0 && gjson.GetBytes(terminal, "response.error.code").Str == "upstream_error" &&
		gjson.GetBytes(terminal, "response.error.message").Str == "Upstream request failed" {
		for _, field := range gjson.GetManyBytes(terminal, "response.error.status_code", "response.error.status", "error.status_code", "error.status", "status_code", "status") {
			if field.Exists() && field.Int() != http.StatusBadRequest {
				return terminal
			}
		}
		return previous
	}
	return terminal
}

func (s *OpenAIGatewayService) observeMediaEvent(ctx context.Context, c *gin.Context, a *Account, model string, headers http.Header, event []byte, retry bool) *UpstreamFailoverError {
	if ctx == nil || s == nil {
		return nil
	}
	route, _ := ctx.Value(mediaRouteKey{}).(*mediaRoute)
	if route == nil || route.required == 0 || a == nil || !a.IsOpenAI() {
		return nil
	}
	status := openAIWSRejectedFieldRetryHTTPStatus(event)
	if inner := gjson.GetBytes(event, "response.error"); inner.IsObject() && !gjson.GetBytes(event, "error").IsObject() && !gjson.GetBytes(event, "status_code").Exists() && !gjson.GetBytes(event, "status").Exists() {
		status = openAIWSErrorHTTPStatusFromRaw(inner.Get("code").Str, inner.Get("type").Str)
	}
	cap := mediaRejection(status, event, route.required)
	if cap == 0 {
		return nil
	}
	return s.mediaFailover(ctx, c, a, model, cap, status, headers, retry && route.replayable)
}

func (s *OpenAIGatewayService) observeMediaRejection(ctx context.Context, c *gin.Context, a *Account, body []byte, status int, headers http.Header, errBody []byte, retry bool) *UpstreamFailoverError {
	if s == nil || a == nil || !a.IsOpenAI() || status != http.StatusBadRequest || ctx == nil {
		return nil
	}
	cap := mediaRejection(status, errBody, openAIMediaRequirements(body))
	if cap == 0 {
		return nil
	}
	// A file, previous response, or already delivered tool result belongs to
	// its original provider. Only a self-contained initial turn may move.
	root := parseRawJSONView(body)
	route, _ := ctx.Value(mediaRouteKey{}).(*mediaRoute)
	retry = retry && route != nil && route.replayable && openAIMediaInitialInputCanReplay(ctx, body)
	return s.mediaFailover(ctx, c, a, root.Get("model").Str, cap, status, headers, retry)
}

func openAIMediaInitialInputCanReplay(ctx context.Context, payload []byte) bool {
	if ctx == nil || isControlledExperiment(ctx) || openAIAgentRecoveryPreservesHistory(ctx) || !OpenAIWSAgentRecoveryCanRetry(ctx) || OpenAIAgentRecoveryNoReplay(ctx) ||
		codexWSAnchorFromContext(ctx) != nil ||
		!openAIEncryptedJSONUnambiguous(payload) {
		return false
	}
	root := parseRawJSONView(payload)
	if !root.IsObject() || openAIWSModelFailureHasCiphertext(root, 0) {
		return false
	}
	for _, key := range []string{"previous_response_id", "conversation", "conversation_id"} {
		if value := root.Get(key); value.Exists() && value.Type != gjson.Null && value.String() != "" {
			return false
		}
	}
	input, messages := root.Get("input"), root.Get("messages")
	if input.Exists() && messages.Exists() {
		return false // Mixed dialects can hide a tool result in the other history.
	}
	if !input.Exists() {
		input = messages
	}
	if input.Type == gjson.String {
		return true
	}
	if !input.IsArray() {
		return false
	}
	for _, item := range input.Array() {
		if !item.IsObject() {
			return false
		}
		if kind := item.Get("type").String(); kind != "" && kind != "message" {
			return false
		}
		switch item.Get("role").String() {
		case "user", "system", "developer":
		default:
			return false
		}
		content := item.Get("content")
		if content.Type == gjson.String {
			continue
		}
		if !content.IsArray() {
			return false
		}
		for _, part := range content.Array() {
			if part.IsObject() && !part.Get("file_id").Exists() {
				switch part.Get("type").Str {
				case "input_audio":
					if part.Get("audio_url").Str != "" || part.Get("input_audio.data").Str != "" {
						continue
					}
				case "input_video_reference":
					if part.Get("execution").Str == "client" && part.Get("video_id").Str != "" {
						continue
					}
				case "input_image":
					if part.Get("image_url").Str != "" {
						continue
					}
				}
			}
			if !part.IsObject() || part.Get("text").Type != gjson.String {
				return false
			}
			if kind := part.Get("type").String(); kind != "input_text" && kind != "text" {
				return false
			}
		}
	}
	return true
}

// Keep this guard independent of the optional history reconstruction machinery.
// Reject nested ciphertext even when it is attached to an otherwise plain item.
func openAIWSModelFailureHasCiphertext(value gjson.Result, depth int) bool {
	if depth > 64 {
		return true
	}
	if !value.IsObject() && !value.IsArray() {
		return false
	}
	opaque := false
	value.ForEach(func(key, child gjson.Result) bool {
		opaque = key.String() == "encrypted_content" || key.String() == "file_id" || openAIWSModelFailureHasCiphertext(child, depth+1)
		return !opaque
	})
	return opaque
}
