package service

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/requesttiming"
)

func (route *pluginRoute) desktopTransportReady() bool {
	rt := route.runtime
	return route.unavailable == "" && rt != nil && rt.wsUpgrade && rt.installation != nil &&
		rt.installation.PluginKey == codexDesktopTransportPluginID && rt.installation.Manifest.ID == codexDesktopTransportPluginID &&
		rt.installation.SignatureStatus == PluginSignatureTrusted && rt.configEnabled.Load() &&
		!rt.draining.Load() && rt.client != nil && !rt.client.Exited()
}

// A v1 HTTP-only plugin keeps bridge priority. A negotiated upgrade
// still traverses the bound plugin and never grants HTTP delivery proofs.
func (s *OpenAIGatewayService) pluginRequiresHTTP(a *Account, body []byte, route *pluginRoute) bool {
	return route != nil && (s.cfg == nil || !s.cfg.Plugins.CodexDesktopNativeWS ||
		!s.nativeWSRoute(a, extractOpenAITopLevelStringFieldFast(body, "model"), route))
}

func (s *OpenAIGatewayService) SetPluginManager(manager *PluginManager) {
	s.pluginManager = manager
}

func (s *OpenAIGatewayService) SetRequestTimezoneProber(prober ProxyExitInfoProber) {
	if s != nil {
		s.requestTimezoneProber = prober
	}
}

// doOpenAIUpstream 只在 OpenAI OAuth 能力绑定已启用时把真实请求交给插件。
// 插件返回标准 http.Response，响应解析、错误映射、SSE 和计费仍由现有核心链处理。
func (s *OpenAIGatewayService) doOpenAIUpstream(request *http.Request, proxyURL string, account *Account) (result *http.Response, resultErr error) {
	route, scoped := openAIRequestProxyFromContext(request.Context(), account.ID)
	// A fresh admission snapshot may disable request routing after acquisition.
	// Reject before send rather than bypassing the scope's cancellation/body fence.
	if route != nil && !account.OpenAIRequestProxyEnabled() {
		return nil, denyOpenAITurn("account_binding_changed")
	}
	if account.OpenAIRequestProxyEnabled() {
		if !scoped {
			return nil, errOpenAIRequestProxyUnavailable
		}
		var bindErr error
		request, bindErr = route.bind(request)
		if bindErr != nil {
			return nil, bindErr
		}
		proxyURL = route.proxy
		defer func() { route.track(result) }()
		if s.codexTicketPinsEgress(request, account) || account.AuthConnectionID != "" {
			return nil, errOpenAIRequestProxyUnavailable
		}
	}
	if s.excelOAuthReauth != nil {
		if err := s.excelOAuthReauth.validateAuthConnectionPolicy(request.Context(), account); err != nil {
			return nil, err
		}
	}
	if account != nil && account.AuthConnectionID != "" {
		if s.excelOAuthReauth == nil {
			return nil, fmt.Errorf("authorization connection service unavailable")
		}
		if err := s.excelOAuthReauth.ValidateAuthConnectionSend(request.Context(), account); err != nil {
			return nil, err
		}
	}
	var phaseGuard *openAIHTTPPhaseGuard
	request, phaseGuard = s.guardOpenAIHTTPRequest(request, account)
	request, finishHeaderTimeout := guardOpenAIResponseHeaderTimeout(request, account)
	defer func() {
		if result != nil && result.Request == nil {
			result.Request = request
		}
		if result != nil && result.Request != nil {
			result.Request = result.Request.WithContext(context.WithValue(result.Request.Context(), openAI429WeeklyObservedAtKey{}, time.Now()))
		}
		result, resultErr = phaseGuard.finish(result, resultErr)
		resultErr = finishHeaderTimeout(result, resultErr)
	}()
	if phaseGuard != nil && phaseGuard.ctx.Err() != nil {
		return nil, context.Cause(phaseGuard.ctx)
	}
	request, safetyInfo := s.applySafetyPromptToRequest(request, account)
	if err := regionalMeterHTTPRequest(request); err != nil {
		return nil, err
	}
	// A physical HTTP retry is a child of this attempt. A plugin annotates
	// the same attempt at dispatch without claiming a physical HTTP trace.
	request, timing := requesttiming.StartAttempt(request, account.ID, int64Value(opsUpstreamProxyID(account)))
	defer func() { timing.Response(result, resultErr) }()
	defer func() {
		if result != nil {
			result = s.wrapSafetyPromptResponse(result, safetyInfo)
		}
	}()
	if account.IsSIWCEnabled() {
		if request.URL == nil || request.URL.Scheme != "https" || request.URL.Host != "api.openai.com" || request.URL.Path != "/v1/responses" {
			return nil, fmt.Errorf("SIWC request must use the official Responses endpoint")
		}
		// Compatibility adapters can add internal headers after building a request.
		// Enforce SIWC headers at the final send boundary as well.
		authorization := request.Header.Get("Authorization")
		applySIWCRequestHeaders(request)
		request.Host = ""
		if err := s.priorityLatencyBeforeSend(request.Context(), account); err != nil {
			return nil, err
		}
		if err := s.fenceAuthConnectionEgress(request.Context(), request, account); err != nil {
			return nil, err
		}
		if err := regionalMeterBeforeSend(request.Context()); err != nil {
			return nil, err
		}
		observeAttempt := s.observePriorityAttempt(request, account)
		resp, err := s.httpUpstream.Do(request, proxyURL, account.ID, account.Concurrency)
		observeAttempt(resp, err)
		if err == nil && resp != nil && resp.StatusCode == http.StatusUnauthorized && s.excelOAuthReauth != nil {
			var cache OpenAITokenCache
			if s.openAITokenProvider != nil {
				cache = s.openAITokenProvider.tokenCache
			}
			s.excelOAuthReauth.rejectSIWCAccessToken(request.Context(), account, strings.TrimPrefix(authorization, "Bearer "), cache)
		}
		return resp, err
	}
	request = s.stickBoundCodexTicketRequest(request, account)
	boundTicket := s.boundCodexTicket(request, account)
	observationTicket := boundTicket
	observationHeaders := request.Header.Clone()
	releaseChat := func() {}
	if boundTicket != nil {
		releaseChat = s.holdCodexTicketChat(account)
	}
	proxyURL, release, err := s.pinCodexTicketEgress(request, account, proxyURL)
	if err != nil {
		releaseChat()
		return nil, err
	}
	if err := controlledSubmission(request.Context(), "native_http"); err != nil {
		release()
		releaseChat()
		return nil, err
	}
	defer func() { controlledHTTPResponse(request.Context(), result) }()
	defer func() {
		observe := resultErr == nil && result != nil && result.StatusCode == http.StatusOK
		result, resultErr = attachCodexTicketEgressRelease(result, resultErr, func() {
			release()
			releaseChat()
			if observe {
				s.observeScheduledAstraCandy(request.Context(), observationHeaders, account, observationTicket)
			}
		})
		if resultErr == nil {
			// Fast admission may have installed the ticket inside the upstream
			// adapter. Capture the binding before observation can revoke it.
			observedRequest := request
			if result != nil && result.Request != nil && s.UnifiedAstraTicketsEnabled(request.Context()) && s.codexTicketRequestBound(result.Request, account) {
				// Timing/fallback layers clone request headers before the routing
				// adapter installs a newly acquired bundle. Observe the sent copy.
				observedRequest = result.Request
			}
			if ticket := s.boundCodexTicket(observedRequest, account); ticket != nil {
				observationTicket = ticket
				observationHeaders = observedRequest.Header.Clone()
			}
			responseBound := boundTicket != nil || s.codexTicketRequestBound(observedRequest, account)
			s.observeCodexTicketResponse(observedRequest, result, account)
			if responseBound && codexResponseMismatches(observedRequest, result, account) && s.settingService.CodexTicketStrictResponse(request.Context()) {
				if result.Body != nil {
					_ = result.Body.Close()
				}
				result = nil
				resultErr = ErrCodexTicketResponseRejected
			}
		}
	}()
	if err := s.priorityLatencyBeforeSend(request.Context(), account); err != nil {
		return nil, err
	}
	if err := s.fenceAuthConnectionEgress(request.Context(), request, account); err != nil {
		return nil, err
	}
	if err := regionalMeterBeforeSend(request.Context()); err != nil {
		return nil, err
	}
	observeAttempt := s.observePriorityAttempt(request, account)
	if s.pluginManager != nil && !account.OpenAIRequestProxyEnabled() {
		response, handled, err := s.pluginManager.RoundTripOpenAIOAuth(request.Context(), request, proxyURL, account)
		if handled {
			observeAttempt(response, err)
			if options, ok := pelicanTestOptionsFromContext(request.Context()); ok && options.nativeOAuthTransport != nil && !IsAstraSourceAcquisition(request.Context()) {
				*options.nativeOAuthTransport = false
			}
			return response, err
		}
	}
	resp, err := s.httpUpstream.Do(request, proxyURL, account.ID, account.Concurrency)
	observeAttempt(resp, err)
	if options, ok := pelicanTestOptionsFromContext(request.Context()); ok && options.nativeOAuthTransport != nil && !IsAstraSourceAcquisition(request.Context()) {
		// Fail-open admission may send natively; a borrowed ticket is never own-credential evidence.
		*options.nativeOAuthTransport = err == nil && resp != nil && !s.codexTicketRequestBound(request, account) &&
			(resp.Request == nil || !s.codexTicketRequestBound(resp.Request, account))
	}
	return resp, err
}

// doOpenAIAccountTestUpstream applies the same stored ticket and transport lifecycle
// as production forwarding. Use the final payload model, after mapping/normalization;
// a self-harvested ticket must not depend on membership in the gateway-reuse target list.
func (s *AccountTestService) doOpenAIAccountTestUpstream(
	request *http.Request,
	proxyURL string,
	account *Account,
	useTLSFallback bool,
	body []byte,
) (result *http.Response, resultErr error) {
	gateway := s.openaiGatewayService
	if account.OpenAIRequestProxyEnabled() {
		if account.AuthConnectionID != "" {
			return nil, errOpenAIRequestProxyUnavailable
		}
		// Scope acquisition is independent of optional plugin/ticket services.
		scopeService := gateway
		if scopeService == nil {
			scopeService = &OpenAIGatewayService{}
		}
		ctx, release, err := scopeService.beginOpenAIRequestProxy(request.Context(), nil, account)
		if err != nil {
			return nil, err
		}
		request = request.WithContext(ctx)
		route, _ := openAIRequestProxyFromContext(ctx, account.ID)
		request, err = route.bind(request)
		if err != nil {
			release()
			return nil, err
		}
		proxyURL = route.proxy
		defer func() {
			if resultErr != nil || result == nil || result.Body == nil {
				release()
				return
			}
			route.track(result)
			result.Body = &openAIRequestProxyOwnedBody{ReadCloser: result.Body, finish: release}
		}()
	}
	model := extractOpenAICodexTicketModel(body)
	if gateway != nil && !IsAstraSourceAcquisition(request.Context()) && request.URL != nil && request.URL.String() == chatgptCodexAPIURL &&
		isOpenAICodexTicketAccount(account, model) && gateway.openAICodexTicketEnabledContext(request.Context()) &&
		gateway.openAICodexTicketGatedModel(model) {
		if err := gateway.applyOpenAICodexTicket(request.Context(), account, model, request.Header, "sse"); err != nil {
			return nil, err
		}
		// This restores the complete cookie/egress bundle, holds it until body close,
		// observes replacements and enforces the configured strict response policy.
		request = request.WithContext(context.WithValue(request.Context(), astraCandySkipObservationKey{}, true))
		return gateway.doOpenAIUpstream(request, proxyURL, account)
	}
	if s.pluginManager != nil && !account.OpenAIRequestProxyEnabled() {
		response, handled, err := s.pluginManager.RoundTripOpenAIOAuth(request.Context(), request, proxyURL, account)
		if handled {
			if options, ok := pelicanTestOptionsFromContext(request.Context()); ok && options.nativeOAuthTransport != nil && !IsAstraSourceAcquisition(request.Context()) {
				*options.nativeOAuthTransport = false
			}
			return response, err
		}
	}
	// Ticket admission (including donor tickets) and handled plugin requests
	// returned above. Only this native transport may certify an own OAuth 401.
	if options, ok := pelicanTestOptionsFromContext(request.Context()); ok && options.nativeOAuthTransport != nil && !IsAstraSourceAcquisition(request.Context()) {
		*options.nativeOAuthTransport = true
	}
	if useTLSFallback {
		return timedAccountTestUpstream(s.httpUpstream).DoWithTLS(
			request,
			proxyURL,
			account.ID,
			account.Concurrency,
			s.tlsFPProfileService.ResolveTLSProfile(account),
		)
	}
	return timedAccountTestUpstream(s.httpUpstream).Do(request, proxyURL, account.ID, account.Concurrency)
}
