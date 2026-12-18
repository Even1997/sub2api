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
	if r == nil || r.userID <= 0 || r.session == "" || r.model == "" || r.disallowLearning ||
		s.cfg == nil || !s.cfg.Gateway.OpenAIWS.ModeRouterV2Enabled || s.wsNodeOwnerEnabled() ||
		!openai.IsCodexOfficialClientByHeaders(c.GetHeader("User-Agent"), c.GetHeader("originator")) {
		return ctx
	}
	p := s.settingService.openAIWSContinuityPolicy(ctx)
	if (!p.TurnRecovery && !p.HistoryRecovery) || !p.matches(r.groupID, r.keyID) || explicitOpenAIRequestSessionID(c, body) == "" ||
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

func (p openAIWSContinuity) matches(r *openAIAgentRecoveryRequest) bool {
	first := p.initial
	return first != nil && r != nil && first.userID == r.userID && first.keyID == r.keyID &&
		first.groupID == r.groupID && first.session == r.session && first.model == r.model
}

func (s *OpenAIGatewayService) ordinaryCodexOAuth(a *Account, model string) bool {
	return a != nil && a.ID > 0 && a.IsOpenAIOAuth() && !a.IsShadow() &&
		!a.IsOpenAIPersonalAccessToken() && !a.IsOpenAIAgentIdentity() && !a.IsExcelOAuth() &&
		a.Extra["openai_excel_bps"] != true && !a.IsExcelBPSEnabled() && !accountHasPrismBrowser(a) && openAIAgentHistoryAccount(a, model) &&
		!a.OpenAIRequestProxyEnabled() && !s.IsOpenAIOAuthRoutedToPlugin(a)
}

func (s *OpenAIGatewayService) continuityRoute(a *Account, model string) bool {
	return s.cfg != nil && s.cfg.Gateway.OpenAIWS.ModeRouterV2Enabled && !s.wsNodeOwnerEnabled() &&
		s.ordinaryCodexOAuth(a, model) &&
		a.ResolveOpenAIResponsesWebSocketV2Mode(s.cfg.Gateway.OpenAIWS.IngressModeDefault) == OpenAIWSIngressModeCtxPool &&
		s.getOpenAIWSProtocolResolver().Resolve(a).Transport == OpenAIUpstreamTransportResponsesWebsocketV2
}

// Only scoped connections enter this check. Never route a sanitized
// first frame to a protected credential or a different adapter.
func (s *OpenAIGatewayService) continuityPool(ctx context.Context, r *openAIAgentRecoveryRequest, allowed func(*Account, string) bool) bool {
	if s.accountRepo == nil && s.schedulerSnapshot == nil {
		return false
	}
	accounts, err := s.listSchedulableAccounts(ctx, &r.groupID, PlatformOpenAI)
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
	return err == nil && live.matches(r.groupID, r.keyID) &&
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
	return len(body) <= openAIWSLocalHistoryLimit && openAIEncryptedJSONUnambiguous(body) &&
		gjson.GetBytes(body, "store").Type == gjson.False && !gjson.GetBytes(body, "conversation").Exists() &&
		!isOpenAIResponsesLiteWebSocketPayload(body)
}

// openAIWSHistoryRepaired lets the ingress re-run its first-turn checks only
// for the new projection. Ordinary requests retain their existing admission.
func openAIWSHistoryRepaired(ctx context.Context) bool {
	r := openAIAgentRecoveryFromContext(ctx)
	return r != nil && r.historyRepair != nil
}
