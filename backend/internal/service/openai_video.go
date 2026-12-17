package service

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const (
	openAIVideosEndpoint            = "/v1/videos"
	openAIVideoOmitDurationExtraKey = "openai_video_omit_duration"
)

func buildOpenAIVideoURL(base string, endpoint GrokMediaEndpoint, requestID string) string {
	videosURL := buildOpenAIEndpointURL(base, openAIVideosEndpoint)
	switch endpoint {
	case GrokMediaEndpointVideosGenerations:
		return videosURL
	case GrokMediaEndpointVideoStatus, GrokMediaEndpointVideoContent:
		requestID = strings.Trim(requestID, "/")
		if requestID == "" || requestID == "." || requestID == ".." {
			return ""
		}
		target := strings.TrimRight(videosURL, "/") + "/" + url.PathEscape(requestID)
		if endpoint == GrokMediaEndpointVideoContent {
			target += "/content"
		}
		return target
	default:
		return ""
	}
}

// Seedance compatible providers default to 720p. Explicit fields agree; a
// resolution encoded in the model supplies the default when fields are absent.
func seedanceVideoResolution(model string, values ...string) (string, error) {
	tier, modelTier := "", ""
	accept := func(candidate string) error {
		if tier != "" && tier != candidate {
			return fmt.Errorf("video resolution fields must agree")
		}
		tier = candidate
		return nil
	}
	for _, part := range strings.FieldsFunc(strings.ToLower(model), func(r rune) bool { return r == '-' || r == '_' || r == '/' }) {
		switch part {
		case "480p", "720p", "1080p", "4k":
			modelTier = part
		}
	}
	for _, value := range values {
		value = strings.ToLower(strings.TrimSpace(value))
		if value == "" {
			continue
		}
		candidate, ok := LookupVideoBillingResolution(value)
		if value == "4k" || value == "2160p" || value == "2160" {
			candidate, ok = "4k", true
		}
		if !ok {
			w, h, pixels := strings.Cut(value, "x")
			width, ew := strconv.Atoi(w)
			height, eh := strconv.Atoi(h)
			if !pixels || ew != nil || eh != nil || width <= 0 || height <= 0 {
				return "", fmt.Errorf("unsupported video resolution")
			}
			switch min(width, height) {
			case 480:
				candidate = "480p"
			case 720:
				candidate = "720p"
			case 1080:
				candidate = "1080p"
			case 2160:
				candidate = "4k"
			default:
				return "", fmt.Errorf("unsupported video resolution")
			}
		}
		if err := accept(candidate); err != nil {
			return "", err
		}
	}
	if modelTier == "4k" && tier != "" && tier != modelTier {
		return "", fmt.Errorf("video resolution conflicts with 4k model")
	}
	if tier == "" {
		tier = modelTier
	}
	if tier == "" {
		tier = VideoBillingResolution720P
	}
	return tier, nil
}

// PrepareCompatibleVideo resolves Seedance's default tier before admission. A 4K
// job must never fall through to legacy 480p pricing, including after a price edit.
func (s *OpenAIGatewayService) PrepareCompatibleVideo(ctx context.Context, key *APIKey, model string, info *GrokMediaRequestInfo) error {
	if !strings.Contains(strings.ToLower(info.Model), "seedance") && !strings.Contains(strings.ToLower(model), "seedance") {
		return nil
	}
	// The channel may add a tier to a generic client model. Retain the
	// client's tier when the mapped name does not carry one.
	tier, err := seedanceVideoResolution(info.Model+"/"+model, info.rawResolution, info.rawResolutionName, info.Size)
	if err != nil {
		return err
	}
	info.Resolution = tier
	if tier != "4k" {
		return nil
	}
	seconds := 0
	for _, v := range []string{info.rawDuration, info.rawSeconds} {
		if v == "" {
			continue
		}
		value, e := strconv.Atoi(v)
		if e != nil || value < 1 || value > VideoBillingMaxDurationSeconds || (seconds != 0 && seconds != value) {
			return fmt.Errorf("invalid or conflicting 4k video duration")
		}
		seconds = value
	}
	if seconds == 0 {
		return fmt.Errorf("4k video requires an explicit duration")
	}
	info.DurationSeconds = seconds
	key = s.apiKeyWithFreshGroupMediaPricing(ctx, key)
	price := s.resolveOpenAIChannelPricing(ctx, model, key)
	if price != nil && (price.Mode == BillingModePerRequest || price.Mode == BillingModeVideo) {
		base := s.resolver.GetRequestTierPrice(price, tier)
		if price.Mode == BillingModeVideo {
			base *= float64(info.DurationSeconds)
		}
		if validCost(base) {
			info.OpenAIVideoBaseCost = &base
			return nil
		}
	}
	return fmt.Errorf("configure an explicit 4k video price before submission")
}

// The creation dialect belongs to the account, not the caller's route alias.
// Restrict it to fixed paths and keep legacy accounts on the original endpoint.
func openAIVideoCreatePath(account *Account) (string, error) {
	raw := account.Credentials["openai_video_create_path"]
	if raw == nil {
		return "/v1/videos", nil
	}
	path, ok := raw.(string)
	if ok {
		switch strings.TrimSpace(path) {
		case "", "/v1/videos":
			return "/v1/videos", nil
		case "/v1/videos/generations":
			return "/v1/videos/generations", nil
		}
	}
	return "", fmt.Errorf("invalid openai_video_create_path: expected /v1/videos or /v1/videos/generations")
}

// Prefer the standard idempotency key. The client request ID is also stable
// across retries from clients that do not send a separate idempotency header.
func VideoOperationKeyHeader(c *gin.Context) string {
	if c == nil || c.Request == nil {
		return ""
	}
	if key := c.GetHeader("Idempotency-Key"); key != "" {
		return key
	}
	return c.GetHeader("X-Client-Request-ID")
}

// ForwardOpenAIVideo relays the canonical OpenAI-compatible async video API.
// It intentionally supports only API-key accounts; OpenAI OAuth/Codex accounts
// do not expose /v1/videos.
func (s *OpenAIGatewayService) ForwardOpenAIVideo(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	endpoint GrokMediaEndpoint,
	requestID string,
	body []byte,
	contentType string,
	channelMappedModel string,
) (*OpenAIForwardResult, error) {
	startTime := time.Now()
	if account == nil || !account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityVideos) {
		return nil, fmt.Errorf("openai video requires an OpenAI API-key account")
	}
	if endpoint != GrokMediaEndpointVideosGenerations && endpoint != GrokMediaEndpointVideoStatus && endpoint != GrokMediaEndpointVideoContent {
		return nil, fmt.Errorf("unsupported openai video endpoint: %s", endpoint)
	}

	if err := CheckUpstreamModeration(ctx, c, account); err != nil {
		return nil, err
	}
	if account.ProxyID != nil && *account.ProxyID > 0 && (account.Proxy == nil || account.Proxy.ID != *account.ProxyID) {
		return nil, fmt.Errorf("video upstream proxy unavailable")
	}

	baseURL, err := s.validateUpstreamBaseURL(account.GetOpenAIBaseURL())
	if err != nil {
		return nil, err
	}
	targetURL := buildOpenAIVideoURL(baseURL, endpoint, requestID)
	if endpoint == GrokMediaEndpointVideosGenerations {
		path, pathErr := openAIVideoCreatePath(account)
		if pathErr != nil {
			return nil, pathErr
		}
		targetURL = buildOpenAIEndpointURL(baseURL, path)
		SetActualOpenAIUpstreamEndpoint(c, path)
	}
	if targetURL == "" {
		return nil, fmt.Errorf("openai video request_id is required")
	}

	clientContentType := contentType
	requestInfo := ParseGrokMediaRequest(contentType, body)
	if owner, ok := ctx.Value(videoTaskOwnerKey{}).(videoTaskOwner); ok && owner.VideoResolution != "" {
		requestInfo.Resolution = owner.VideoResolution
		requestInfo.OpenAIVideoBaseCost = owner.OpenAIVideoBaseCost
		requestInfo.DurationSeconds = owner.VideoDurationSeconds
	}
	requestModel := strings.TrimSpace(channelMappedModel)
	if requestModel == "" {
		requestModel = requestInfo.Model
	}
	upstreamModel := requestModel
	if endpoint == GrokMediaEndpointVideosGenerations {
		upstreamModel = strings.TrimSpace(account.GetMappedModel(requestModel))
		if upstreamModel == "" {
			upstreamModel = requestModel
		}
		// Account mapping happens after admission. Never send an unquoted
		// 4K job or discard the duration used to calculate its price.
		if strings.Contains(strings.ToLower(upstreamModel), "seedance") {
			tier, tierErr := seedanceVideoResolution(upstreamModel, requestInfo.rawResolution, requestInfo.rawResolutionName, requestInfo.Size)
			if tierErr != nil || (tier == "4k" && requestInfo.OpenAIVideoBaseCost == nil) {
				return nil, fmt.Errorf("mapped Seedance model requires a compatible video quote")
			}
		}
		if requestInfo.OpenAIVideoBaseCost != nil && account.getExtraBool(openAIVideoOmitDurationExtraKey) {
			return nil, fmt.Errorf("quoted 4k video requires an account that forwards duration")
		}
		body, contentType, err = rewriteOpenAIImagesModel(body, contentType, upstreamModel)
		if err != nil {
			return nil, fmt.Errorf("rewrite openai video model: %w", err)
		}
		if account.getExtraBool(openAIVideoOmitDurationExtraKey) && gjson.ValidBytes(body) {
			body, err = sjson.DeleteBytes(body, "duration")
			if err == nil {
				body, err = sjson.DeleteBytes(body, "seconds")
			}
			if err != nil {
				return nil, fmt.Errorf("strip openai video duration: %w", err)
			}
		}
		SetOpsUpstreamModel(c, upstreamModel)
	}

	upstreamCtx, releaseUpstreamCtx := detachUpstreamContext(ctx)
	defer releaseUpstreamCtx()
	token, _, err := s.GetAccessToken(upstreamCtx, account)
	if err != nil {
		return nil, err
	}
	upstreamReq, err := s.buildOpenAIVideoRequest(upstreamCtx, c, account, endpoint, targetURL, body, contentType, token)
	if err != nil {
		return nil, err
	}
	var operation *VideoTaskRecord
	created := true
	if endpoint == GrokMediaEndpointVideosGenerations {
		// The multipart writer generates a new boundary on every rewrite.
		// The original form (including uploads) is already in owner.ClientHash;
		// bind the remaining variable input, the resolved model, not the boundary.
		fingerprint := body
		if strings.HasPrefix(contentType, "multipart/form-data;") {
			fingerprint = []byte(upstreamModel)
		}
		operation, created, err = s.reserveVideoOperation(upstreamCtx, VideoOperationKeyHeader(c), account, targetURL, clientContentType, token, fingerprint, GrokVideoPendingBilling{
			BillingModel: requestModel, UpstreamModel: upstreamModel,
			VideoResolution: requestInfo.Resolution, VideoDurationSeconds: requestInfo.DurationSeconds,
			OpenAIVideoBaseCost: requestInfo.OpenAIVideoBaseCost,
		})
		if err != nil {
			status, code := http.StatusServiceUnavailable, "video_task_storage_unavailable"
			if strings.Contains(err.Error(), "idempotency_conflict") {
				status, code = http.StatusConflict, "idempotency_conflict"
			}
			if strings.Contains(err.Error(), "Idempotency-Key must") {
				status, code = http.StatusBadRequest, "invalid_idempotency_key"
			}
			MarkResponseCommitted(c)
			c.JSON(status, gin.H{"error": gin.H{"type": code, "message": code}})
			return nil, err
		}
		if operation != nil {
			upstreamReq.Header.Set("Idempotency-Key", operation.OperationKey)
			if !created && operation.ResponseStatus == 0 {
				MarkResponseCommitted(c)
				c.Header("Retry-After", "5")
				c.JSON(http.StatusConflict, gin.H{"error": gin.H{"type": "idempotency_in_progress", "message": "Video submission is awaiting confirmation; keep this operation key"}})
				return nil, fmt.Errorf("video submission awaiting confirmation")
			}
		}
	}

	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	upstreamStart := time.Now()
	var resp *http.Response
	if operation != nil && !created {
		resp = &http.Response{StatusCode: operation.ResponseStatus, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(operation.ResponseBody))}
		c.Header("Idempotency-Replayed", "true")
	} else {
		resp, err = s.doOpenAIUpstream(upstreamReq, proxyURL, account)
	}
	SetOpsLatencyMs(c, OpsUpstreamLatencyMsKey, time.Since(upstreamStart).Milliseconds())
	if err != nil {
		return nil, s.handleOpenAIUpstreamTransportError(ctx, c, account, err, false)
	}
	defer resp.Body.Close()

	requestIDHeader := firstNonEmpty(resp.Header.Get("x-request-id"), resp.Header.Get("request-id"), resp.Header.Get("xai-request-id"))
	if resp.StatusCode >= 300 && resp.StatusCode < 400 && endpoint == GrokMediaEndpointVideosGenerations {
		return nil, fmt.Errorf("video submission returned an unexpected redirect")
	}
	if endpoint == GrokMediaEndpointVideoContent {
		if resp.StatusCode >= 400 && resp.StatusCode != http.StatusRequestedRangeNotSatisfiable {
			return s.handleOpenAIVideoErrorResponse(upstreamCtx, c, account, resp, targetURL, requestIDHeader, upstreamModel)
		}
		media := resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusPartialContent
		if media {
			kind, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
			if kind == "" || kind == "application/octet-stream" {
				// A non-initial byte range starts inside the file and has no signature.
				if resp.StatusCode == http.StatusOK && upstreamReq.Method == http.MethodGet {
					var head [12]byte
					n, _ := io.ReadFull(resp.Body, head[:])
					kind = VideoTaskMediaType("application/octet-stream", head[:n])
					resp.Body = io.NopCloser(io.MultiReader(bytes.NewReader(head[:n]), resp.Body))
				} else {
					kind = "application/octet-stream"
				}
			}
			if !strings.HasPrefix(kind, "video/") && kind != "application/octet-stream" && !(kind == "multipart/byteranges" && resp.StatusCode == http.StatusPartialContent) {
				return nil, fmt.Errorf("video content response does not contain media")
			}
		}
		if err := writeGrokMediaContentResponse(c, resp); err != nil {
			return nil, err
		}
		result := &OpenAIForwardResult{
			RequestID:       requestIDHeader,
			ResponseID:      strings.TrimSpace(requestID),
			ResponseHeaders: resp.Header.Clone(),
			Duration:        time.Since(startTime),
		}
		if media && upstreamReq.Method == http.MethodGet && c.Writer.Size() > 0 {
			result.VideoCount = 1
		}
		return result, nil
	}
	respBody, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, openAITooLargeError)
	if err != nil {
		return nil, err
	}
	var usage grokMediaUsageMetadata
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		// Validate the original identity before rewriting URLs or saving a
		// successful operation. Ambiguous submissions must stay pending.
		usage, err = openAIVideoUsageFromResponse(endpoint, requestInfo, respBody, requestID)
		if err != nil {
			MarkResponseCommitted(c)
			c.JSON(http.StatusBadGateway, gin.H{"error": gin.H{"type": "video_task_mismatch", "message": "Invalid video task receipt; keep the same operation key"}})
			return nil, err
		}
	}
	if operation != nil && created && (resp.StatusCode >= 200 && resp.StatusCode < 300 || resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != 408 && resp.StatusCode != 409 && resp.StatusCode != 429) {
		operation.ResponseStatus, operation.ResponseBody = resp.StatusCode, respBody
		if resp.StatusCode < 300 {
			operation.TaskID = usage.ResponseID
		}
		if err := s.videoTaskRepo.Finish(upstreamCtx, operation); err != nil {
			MarkResponseCommitted(c)
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": gin.H{"type": "video_receipt_pending", "message": "Video receipt could not be saved; keep the same operation key"}})
			return nil, err
		}
	}
	if resp.StatusCode >= 400 {
		resp.Body = io.NopCloser(bytes.NewReader(respBody))
		return s.handleOpenAIVideoErrorResponse(upstreamCtx, c, account, resp, targetURL, requestIDHeader, upstreamModel)
	}
	if endpoint == GrokMediaEndpointVideoStatus {
		respBody = rewriteOpenAIVideoContentURLs(respBody, requestID, grokMediaContentProxyURL(c, requestID))
	}
	writeGrokMediaResponse(c, resp, respBody, s.responseHeaderFilter)
	resultModel := requestModel
	billingModel := requestModel
	if endpoint == GrokMediaEndpointVideoStatus {
		resultModel = usage.Model
		billingModel = usage.BillingModel
	}
	return &OpenAIForwardResult{
		RequestID:            requestIDHeader,
		ResponseID:           usage.ResponseID,
		Usage:                usage.Usage,
		Model:                resultModel,
		BillingModel:         billingModel,
		UpstreamModel:        upstreamModel,
		ResponseHeaders:      resp.Header.Clone(),
		Duration:             time.Since(startTime),
		VideoCount:           usage.VideoCount,
		VideoResolution:      usage.VideoResolution,
		VideoDurationSeconds: usage.VideoDurationSeconds,
	}, nil
}

func (s *OpenAIGatewayService) buildOpenAIVideoRequest(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	endpoint GrokMediaEndpoint,
	targetURL string,
	body []byte,
	contentType string,
	token string,
) (*http.Request, error) {
	var bodyReader io.Reader
	if endpoint.RequiresRequestBody() {
		bodyReader = bytes.NewReader(body)
	}
	requestCtx := WithHTTPUpstreamProfile(ctx, HTTPUpstreamProfileOpenAI)
	// Neither a paid POST nor its credential may follow a provider redirect.
	requestCtx = WithHTTPUpstreamRedirectsDisabled(requestCtx)
	req, err := http.NewRequestWithContext(requestCtx, endpoint.httpMethod(), targetURL, bodyReader)
	if err != nil {
		return nil, err
	}
	if endpoint == GrokMediaEndpointVideosGenerations {
		// Idempotency-Key otherwise lets net/http replay this POST on a reused
		// connection failure. Only the persisted receipt may satisfy a retry.
		req.GetBody = nil
	}
	authHeaders, err := s.buildOpenAIAuthenticationHeaders(ctx, account, token)
	if err != nil {
		return nil, fmt.Errorf("build openai video authentication headers: %w", err)
	}
	for key, values := range authHeaders {
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}
	if endpoint.RequiresRequestBody() {
		if c != nil && c.Request != nil {
			for key, values := range c.Request.Header {
				if !openaiPassthroughAllowedHeaders[strings.ToLower(key)] {
					continue
				}
				for _, value := range values {
					req.Header.Add(key, value)
				}
			}
		}
		if strings.TrimSpace(contentType) == "" {
			contentType = "application/json"
		}
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("Accept", "application/json")
		if c != nil && c.GetHeader("Idempotency-Key") != "" {
			req.Header.Set("Idempotency-Key", c.GetHeader("Idempotency-Key"))
		}
	} else if endpoint == GrokMediaEndpointVideoContent {
		req.Header.Set("Accept", "*/*")
		if c != nil {
			if c.Request.Method == http.MethodHead {
				req.Method = http.MethodHead
			}
			if c.Query("download") == "1" || strings.HasSuffix(c.Request.URL.Path, "/download") {
				query := req.URL.Query()
				query.Set("download", "1")
				req.URL.RawQuery = query.Encode()
			}
			if rangeHeader := strings.TrimSpace(c.GetHeader("Range")); rangeHeader != "" {
				req.Header.Set("Range", rangeHeader)
			}
			if value := c.GetHeader("If-Range"); value != "" {
				req.Header.Set("If-Range", value)
			}
		}
	} else {
		req.Header.Set("Accept", "application/json")
	}
	req.Header.Del("User-Agent")
	if account.UsesOpenAICodexProtocol() {
		enforceCodexIdentityHeadersWithUA(req.Header, account.GetOpenAIUserAgent())
	} else if customUA := account.GetOpenAIUserAgent(); customUA != "" {
		req.Header.Set("User-Agent", customUA)
	} else {
		req.Header.Set("User-Agent", resolveCodexOutboundIdentity("").userAgent)
	}
	account.ApplyHeaderOverrides(req.Header)
	return req, nil
}

func (s *OpenAIGatewayService) handleOpenAIVideoErrorResponse(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	resp *http.Response,
	targetURL string,
	requestIDHeader string,
	upstreamModel string,
) (*OpenAIForwardResult, error) {
	body := s.readUpstreamErrorBody(resp)
	upstreamMsg := sanitizeUpstreamErrorMessage(strings.TrimSpace(extractUpstreamErrorMessage(body)))
	if upstreamMsg == "" {
		upstreamMsg = fmt.Sprintf("OpenAI-compatible video upstream returned status %d", resp.StatusCode)
	}
	upstreamDetail := ""
	if s.cfg != nil && s.cfg.Gateway.LogUpstreamErrorBody {
		maxBytes := s.cfg.Gateway.LogUpstreamErrorBodyMaxBytes
		if maxBytes <= 0 {
			maxBytes = 2048
		}
		upstreamDetail = truncateString(string(body), maxBytes)
	}
	setOpsUpstreamError(c, resp.StatusCode, upstreamMsg, upstreamDetail)
	if s.shouldFailoverOpenAIUpstreamResponse(account, resp.StatusCode, upstreamMsg, body) {
		appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
			Platform:           account.Platform,
			AccountID:          account.ID,
			AccountName:        account.Name,
			UpstreamStatusCode: resp.StatusCode,
			UpstreamRequestID:  requestIDHeader,
			UpstreamURL:        safeUpstreamURL(targetURL),
			Kind:               "failover",
			Message:            upstreamMsg,
			Detail:             upstreamDetail,
		})
		shouldDisable := s.handleFailoverSideEffects(ctx, resp, account, body, upstreamModel)
		retryableOnSameAccount := !shouldDisable && account.IsPoolMode() && account.IsPoolModeRetryableStatus(resp.StatusCode)
		if account.IsOpenAIOAuthLike() && resp.StatusCode == http.StatusTooManyRequests {
			return nil, s.newOpenAIAccountFailoverError(account, resp.StatusCode, resp.Header, body, upstreamMsg, shouldDisable, retryableOnSameAccount)
		}
		if isOpenAIHTTPUpstreamAccessStateError(resp.StatusCode, upstreamMsg, body) {
			return nil, s.openAIUpstreamFailoverError(resp.StatusCode, resp.Header, body, upstreamMsg, retryableOnSameAccount)
		}
		return nil, &UpstreamFailoverError{
			StatusCode:             resp.StatusCode,
			ResponseBody:           body,
			ResponseHeaders:        resp.Header.Clone(),
			RetryableOnSameAccount: retryableOnSameAccount,
		}
	}

	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
		Platform:           account.Platform,
		AccountID:          account.ID,
		AccountName:        account.Name,
		UpstreamStatusCode: resp.StatusCode,
		UpstreamRequestID:  requestIDHeader,
		UpstreamURL:        safeUpstreamURL(targetURL),
		Kind:               "http_error",
		Message:            upstreamMsg,
		Detail:             upstreamDetail,
	})
	MarkResponseCommitted(c)
	writeGrokMediaResponse(c, resp, body, s.responseHeaderFilter)
	return nil, fmt.Errorf("openai video upstream error: %d %s", resp.StatusCode, upstreamMsg)
}

func openAIVideoUsageFromResponse(endpoint GrokMediaEndpoint, requestInfo GrokMediaRequestInfo, responseBody []byte, requestID string) (grokMediaUsageMetadata, error) {
	id, err := videoReceiptTaskID(responseBody, requestID)
	if err != nil || id == "" {
		return grokMediaUsageMetadata{}, errInvalidVideoReceipt
	}
	usage, _ := extractOpenAIUsageFromJSONBytes(responseBody)
	meta := grokMediaUsageMetadata{Usage: usage, ResponseID: id}
	switch endpoint {
	case GrokMediaEndpointVideosGenerations:
		meta.Model = requestInfo.Model
		meta.BillingModel = requestInfo.Model
		meta.VideoResolution = requestInfo.Resolution
		meta.VideoDurationSeconds = requestInfo.DurationSeconds
	case GrokMediaEndpointVideoStatus:
		if videoReceiptStatus(responseBody) != "completed" {
			return meta, nil
		}
		sources, err := videoReceiptSources(responseBody, id)
		if err != nil || len(sources) == 0 {
			return meta, err
		}
		meta.Model = openAIVideoString(responseBody, "model", "data.model", "video.model", "data.video.model")
		meta.BillingModel = meta.Model
		meta.VideoCount = 1
		if resolution := openAIVideoString(responseBody, "resolution", "resolution_name", "video.resolution", "data.resolution", "data.resolution_name", "data.video.resolution"); resolution != "" {
			meta.VideoResolution = NormalizeVideoBillingResolutionOrDefault(resolution)
		}
		if duration := openAIVideoInt(responseBody, "duration", "seconds", "video.duration", "video.seconds", "data.duration", "data.seconds", "data.video.duration", "data.video.seconds"); duration > 0 {
			meta.VideoDurationSeconds = NormalizeVideoBillingDurationSecondsOrDefault(duration)
		}
	}
	return meta, nil
}

func openAIVideoString(body []byte, paths ...string) string {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return ""
	}
	for _, path := range paths {
		if value := strings.TrimSpace(gjson.GetBytes(body, path).String()); value != "" {
			return value
		}
	}
	return ""
}

func openAIVideoInt(body []byte, paths ...string) int {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return 0
	}
	for _, path := range paths {
		value := gjson.GetBytes(body, path)
		if !value.Exists() {
			continue
		}
		if value.Type == gjson.Number {
			return int(value.Int())
		}
		if parsed, err := strconv.Atoi(strings.TrimSpace(value.String())); err == nil {
			return parsed
		}
	}
	return 0
}
