package service

import (
	"context"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

type openAIWSContinuityKey struct{}

type openAIWSContinuity struct {
	initial       *openAIAgentRecoveryRequest
	identity      string
	turn, history bool
}

// WithOpenAIWSContinuity marks eligible new Codex connections. This is not
// authority to rebuild: actual account, adapter and wire checks occur later.
func (s *OpenAIGatewayService) WithOpenAIWSContinuity(ctx context.Context, c *gin.Context, body []byte) context.Context {
	r := openAIAgentRecoveryFromContext(ctx)
	if r == nil || r.userID <= 0 || r.keyID <= 0 || r.groupID < 0 || r.session == "" || r.model == "" || r.disallowLearning ||
		s.cfg == nil || !s.cfg.Gateway.OpenAIWS.ModeRouterV2Enabled || s.wsNodeOwnerEnabled() ||
		!openai.IsCodexOfficialClientByHeaders(c.GetHeader("User-Agent"), c.GetHeader("originator")) {
		return ctx
	}
	p := s.settingService.openAIWSContinuityPolicy(ctx)
	if (!p.TurnRecovery && !p.HistoryRecovery) || explicitOpenAIRequestSessionID(c, body) == "" ||
		!s.settingService.IsOpenAI409OmitEncryptedHistoryEnabledCached(ctx) {
		return ctx
	}
	identity := CyberSessionExplicitBlockKey(r.keyID, c, body)
	if identity == "" {
		return ctx // A cache affinity hint alone cannot identify a conversation.
	}
	// Tool history can be examined before the scheduler selects an
	// account. Keep mixed or unavailable pools on the original path.
	poolCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if !s.continuityPool(poolCtx, r, s.continuityRoute) {
		return ctx
	}
	return context.WithValue(ctx, openAIWSContinuityKey{}, openAIWSContinuity{
		initial: r, identity: identity, turn: p.TurnRecovery, history: p.HistoryRecovery && s.cfg.OpenAIWSClientHistoryRecoveryEnabled(),
	})
}

func wsContinuity(ctx context.Context) openAIWSContinuity {
	p, _ := ctx.Value(openAIWSContinuityKey{}).(openAIWSContinuity)
	return p
}

func OpenAIWSCanWaitForAccount(ctx context.Context) bool {
	p := wsContinuity(ctx)
	return p.turn && p.history && p.matches(openAIAgentRecoveryFromContext(ctx))
}

// Only before the first upstream attempt. A busy slot does not grant
// permission to move provider state, dispatches or pending tool results.
func (s *OpenAIGatewayService) CanReselectBusyOpenAIAccount(ctx context.Context, c *gin.Context, account *Account, model string, body []byte) bool {
	return c.GetHeader(openAIWSTurnStateHeader) == "" && (s.ordinaryCodexOAuth(account, model) || s.continuityRoute(account, model)) &&
		!s.protectsAgentDispatch(c, body) && openAIWSSSEQuotaReplayable(ctx, body)
}

func (p openAIWSContinuity) matches(r *openAIAgentRecoveryRequest) bool {
	first := p.initial
	return first != nil && r != nil && first.userID == r.userID && first.keyID == r.keyID &&
		first.groupID == r.groupID && first.session == r.session && first.model == r.model
}

func (s *OpenAIGatewayService) ordinaryCodexOAuth(a *Account, model string) bool {
	return ordinaryCodexOAuthAccount(a, model) && !s.IsOpenAIOAuthRoutedToPlugin(a)
}

func ordinaryCodexOAuthAccount(a *Account, model string) bool {
	return a != nil && a.ID > 0 && a.IsOpenAIOAuth() && !a.IsShadow() &&
		!a.IsOpenAIPersonalAccessToken() && !a.IsOpenAIAgentIdentity() && !a.IsExcelOAuth() &&
		a.Extra["openai_excel_bps"] != true && !a.IsExcelBPSEnabled() && !accountHasPrismBrowser(a) && openAIAgentHistoryAccount(a, model) &&
		!a.OpenAIRequestProxyEnabled()
}

func (s *OpenAIGatewayService) continuityRoute(a *Account, model string) bool {
	return s.nativeWSRoute(a, model, s.pluginManager.openAIOAuthRoute(a))
}

func (s *OpenAIGatewayService) nativeWSRoute(a *Account, model string, route *pluginRoute) bool {
	return s.cfg != nil && s.cfg.Gateway.OpenAIWS.ModeRouterV2Enabled && !s.wsNodeOwnerEnabled() &&
		ordinaryCodexOAuthAccount(a, model) &&
		(route == nil || (s.cfg.Plugins.CodexDesktopNativeWS && a.IsOpenAIResponsesWebSocketV2Enabled() && route.desktopTransportReady())) &&
		a.ResolveOpenAIResponsesWebSocketV2Mode(s.cfg.Gateway.OpenAIWS.IngressModeDefault) == OpenAIWSIngressModeCtxPool &&
		s.getOpenAIWSProtocolResolver().Resolve(a).Transport == OpenAIUpstreamTransportResponsesWebsocketV2
}

// Check the same pool as the scheduler, including ungrouped keys.
func (s *OpenAIGatewayService) continuityPool(ctx context.Context, r *openAIAgentRecoveryRequest, allowed func(*Account, string) bool) bool {
	if s.accountRepo == nil && s.schedulerSnapshot == nil {
		return false
	}
	var groupID *int64
	if r.groupID > 0 {
		groupID = &r.groupID
	}
	accounts, err := s.listSchedulableAccounts(ctx, groupID, PlatformOpenAI)
	if err != nil || len(accounts) == 0 {
		return false
	}
	for i := range accounts {
		if !allowed(&accounts[i], r.model) {
			return false
		}
	}
	return true
}

// Re-read before the physical write so disabling either switch also stops
// future repairs on long-lived connections. It never opts an old socket in.
func (s *OpenAIGatewayService) continuityStillAllowed(ctx context.Context, r *openAIAgentRecoveryRequest, history bool) bool {
	p := wsContinuity(ctx)
	if !p.matches(r) || r.disallowLearning || (history && !p.history) || (!history && !p.turn) {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	live, err := s.settingService.GetOpenAIWSContinuity(ctx)
	if history && r.historyRepair != nil && r.historyRepair.receipts != nil && !live.TurnRecovery {
		return false
	}
	return err == nil &&
		((history && live.HistoryRecovery) || (!history && live.TurnRecovery)) &&
		s.settingService.IsOpenAI409OmitEncryptedHistoryEnabled(ctx) && s.continuityPool(ctx, r, s.continuityRoute)
}

func openAIWSInitialWindow(c *gin.Context) string {
	if id := strings.TrimSpace(c.GetHeader("x-codex-window-id")); id != "" {
		return id
	}
	return strings.TrimSpace(gjson.Get(c.GetHeader(openAIWSTurnMetadataHeader), "window_id").String())
}

func openAIWSContinuityFrame(body []byte) bool {
	return openAIWSStatelessFrame(body) && !isOpenAIResponsesLiteWebSocketPayload(body)
}

func openAIWSStatelessFrame(body []byte) bool {
	return len(body) <= openAIWSLocalHistoryLimit && openAIEncryptedJSONUnambiguous(body) &&
		gjson.GetBytes(body, "store").Type == gjson.False && !gjson.GetBytes(body, "conversation").Exists()
}

// openAIWSHistoryRepaired lets the ingress re-run its first-turn checks only
// for the new projection. Ordinary requests retain their existing admission.
func openAIWSHistoryRepaired(ctx context.Context) bool {
	r := openAIAgentRecoveryFromContext(ctx)
	return r != nil && r.historyRepair != nil
}
