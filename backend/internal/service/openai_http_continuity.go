package service

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/pkg/jsonfast"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"go.uber.org/zap"
)

type openAIHTTPContinuityKey struct{}

type openAIHTTPContinuity struct {
	identity string
	repair   *openAIHTTPRepair
}

type openAIHTTPRepair struct {
	previous, principal string
	desktopID           int64
	owner               openAIAgentRecoveryBinding
	proofs              map[string]string
	input, controls     [32]byte
}

// Only actual HTTP deliveries can issue HTTP receipts. Keep the trusted
// Desktop transport separate from direct OAuth and from WS delivery proofs.
func (s *OpenAIGatewayService) httpContinuityRoute(a *Account, model string) (int64, bool) {
	route := s.pluginManager.openAIOAuthRoute(a)
	if route == nil {
		return 0, ordinaryCodexOAuthAccount(a, model)
	}
	return route.pluginID, route.pluginID > 0 && s.nativeWSRoute(a, model, route) && s.cfg.OpenAIWSClientHistoryRecoveryEnabled()
}

func (s *OpenAIGatewayService) httpContinuityPool(ctx context.Context, r *openAIAgentRecoveryRequest) (int64, bool) {
	var desktopID int64 = -1
	ok := s.continuityPool(ctx, r, func(a *Account, model string) bool {
		id, allowed := s.httpContinuityRoute(a, model)
		if !allowed || (desktopID >= 0 && id != desktopID) {
			return false
		}
		desktopID = id
		return s.resolveUpstreamProtocolFor(ctx, a, APIProtocolResponses, a.GetMappedModel(model)) == APIProtocolResponses
	})
	return desktopID, ok
}

func httpReceiptIdentity(identity string, desktopID int64) string {
	if desktopID == 0 {
		return identity // Preserve existing direct HTTP receipts.
	}
	return openAIToolHash([]any{"desktop-http", desktopID, identity})
}

// PrepareOpenAIHTTPContinuity runs after the original request audit, before
// budgeting, admission and selection. It never consumes a response pointer.
// Paired history keeps its native representation and original authorization.
func (s *OpenAIGatewayService) PrepareOpenAIHTTPContinuity(ctx context.Context, c *gin.Context, body []byte, session, model string) (context.Context, []byte, bool, error) {
	if s == nil || c == nil || c.Request == nil || c.Request.Method != http.MethodPost || c.Request.URL == nil || strings.TrimRight(c.Request.URL.Path, "/") != "/v1/responses" ||
		session == "" || model == "" || GetOpenAIClientTransport(c) == OpenAIClientTransportWS || isOpenAIResponsesLiteHeader(c.GetHeader(responsesLiteHeader)) || isOpenAINativeCompactionV2(c) ||
		!openai.IsCodexOfficialClientByHeaders(c.GetHeader("User-Agent"), c.GetHeader("originator")) {
		return ctx, body, false, nil
	}
	p := s.settingService.openAIWSContinuityPolicy(ctx)
	if !p.HTTPRecovery {
		return ctx, body, false, nil
	}
	key := getAPIKeyIDFromContext(c)
	r := &openAIAgentRecoveryRequest{userID: openAIAgentRecoveryHTTPUser(c, key), keyID: key, groupID: getOpenAIGroupIDFromContext(c), session: session, model: model}
	if r.userID <= 0 || key <= 0 || r.groupID < 0 || !s.settingService.IsOpenAI409OmitEncryptedHistoryEnabledCached(ctx) || explicitOpenAIRequestSessionID(c, body) == "" {
		return ctx, body, false, nil
	}
	reader, ok := s.cache.(openAIToolBatchReader)
	if _, shared := s.cache.(openAIWSRepairCache); !shared || !ok {
		return ctx, body, false, nil
	}
	scope := openAIHTTPContinuity{identity: CyberSessionExplicitBlockKey(key, c, body)}
	if scope.identity == "" || ctx.Value(openAIReadableShadowContextKey{}) != nil {
		return ctx, body, false, nil
	}
	root := parseRawJSONView(body)
	previous := root.Get("previous_response_id")
	if (previous.Exists() && (previous.Str == "" || strings.TrimSpace(previous.Str) != previous.Str)) ||
		root.Get("conversation").Exists() || (root.Get("store").Exists() && root.Get("store").Type != gjson.False) {
		return ctx, body, false, nil
	}
	var counts openAIRecoveryToolCounts
	if bytes.Contains(body, []byte("_call_output")) || jsonfast.HasASCIIIdentUnicodeEscape(body) {
		counts, _ = inspectOpenAIWSCompletedTools(body)
	}
	if counts.results == 0 {
		if previous.Exists() {
			return ctx, body, false, nil
		}
		return context.WithValue(ctx, openAIHTTPContinuityKey{}, scope), body, false, nil
	}
	checkCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	desktopID, allowed := s.httpContinuityPool(checkCtx, r)
	if !allowed {
		return ctx, body, false, nil
	}
	r.diagnostics.tools = counts
	check, err := s.checkSubmittedToolResults(checkCtx, r, body, true)
	if err != nil {
		return ctx, body, false, err
	}
	input := root.Get("input")
	if !input.IsArray() {
		return ctx, body, false, nil
	}
	if check.hasContext && check.next == nil {
		if previous.Exists() {
			return ctx, body, false, nil
		}
		// Matching Codex aliases (e.g. call_ and fc_) remain legal. An unrelated
		// call must never let the adapter silently strip an orphan result.
		if check.unpaired {
			return ctx, body, false, openAIRecoveryDiagnosticError("tool_pair_mismatch", "tool_unpaired", r)
		}
		return context.WithValue(ctx, openAIHTTPContinuityKey{}, scope), body, false, nil
	}
	var items []json.RawMessage
	var kinds, fingerprints map[string]string
	var goal bool
	if check.next != nil {
		kinds, fingerprints = check.next.kinds, check.next.fingerprints
	} else {
		if len(body) > openAIWSLocalHistoryLimit || !utf8.Valid(body) || !openAIEncryptedJSONUnambiguous(body) || counts.results > 64 || counts.duplicate != 0 || counts.invalid != 0 || counts.incomplete != 0 {
			return ctx, body, false, openAIRecoveryDiagnosticError("tool_pair_mismatch", "tool_invalid", r)
		}
		items, kinds, goal = openAIReportedOutputs(r, input)
		if len(kinds) == 0 {
			return ctx, body, false, openAIRecoveryDiagnosticError("tool_pair_mismatch", "tool_unpaired", r)
		}
	}
	keys := make([]string, 0, len(kinds))
	for k := range kinds {
		keys = append(keys, k)
	}
	proofs, err := awaitOpenAIToolReceipts(checkCtx, reader, keys, "http:")
	if err != nil {
		return ctx, body, false, err
	}
	owner, valid := openAIHTTPReceiptOwner(proofs, kinds, fingerprints, httpReceiptIdentity(scope.identity, desktopID), root.Get("model").Str, previous.Str)
	if !valid {
		if check.next != nil {
			return ctx, body, false, openAIRecoveryDiagnosticError("tool_already_submitted", "tool_duplicate", r)
		}
		return ctx, body, false, openAIRecoveryDiagnosticError("tool_pair_mismatch", "tool_provenance_unknown", r)
	}
	if previous.Exists() {
		if err := s.checkHTTPRepairPointer(checkCtx, r, previous.Str, owner.accountID); err != nil {
			return ctx, body, false, err
		}
	}
	// Paired history stays native. Only an output-only delta needs a
	// readable task and a non-executable representation of the result.
	clean := body
	if check.next != nil {
		clean = check.next.input
	} else {
		if !goal && !(len(items) == len(kinds) && openAIExplicitInstructionGoal(root.Get("instructions"))) {
			return ctx, body, false, openAIRecoveryDiagnosticError("tool_goal_required", "readable_intent_missing", r)
		}
		// This receipt is spent on the first write. Keep the entire current
		// result even if the client also supplied a new user message.
		for i, raw := range items {
			if strings.HasSuffix(gjson.GetBytes(raw, "type").Str, "_output") {
				text := openAIReportedToolText(gjson.Result{}, gjson.ParseBytes(raw), openAILiveToolText)
				items[i], _ = json.Marshal(map[string]string{"type": "message", "role": "assistant", "content": text})
			}
		}
		clean, err = setOpenAIWSPayloadInputSequence(body, items, true)
		if err == nil && previous.Exists() {
			clean, err = sjson.DeleteBytes(clean, "previous_response_id")
		}
	}
	if err != nil || len(clean) > openAIWSLocalHistoryLimit {
		return ctx, body, false, openAIAgentRecoveryError("readable_history_unsupported")
	}
	if dispatch := s.agentDispatch(body, r.groupID); dispatch != nil && !dispatch.intact(clean) {
		if dispatch.protected() {
			return ctx, body, false, dispatch.refuse()
		}
		dispatch.record("would_rewrite_http_continuity")
	}
	scope.repair = &openAIHTTPRepair{
		previous: strings.Clone(previous.Str), principal: r.toolKey(scope.identity), owner: owner, proofs: proofs, desktopID: desktopID,
		input: openAIAgentRecoveryInputDigest(clean), controls: openAI409ControlsDigest(clean),
	}
	return context.WithValue(WithRecoveredContextPrivacy(ctx), openAIHTTPContinuityKey{}, scope), clean, true, nil
}

// Both transports accept at most one user task before or after the batch.
func openAIReportedOutputs(r *openAIAgentRecoveryRequest, input gjson.Result) ([]json.RawMessage, map[string]string, bool) {
	var items []json.RawMessage
	kinds := make(map[string]string)
	goal := false
	parts := input.Array()
	for i, item := range parts {
		kind := item.Get("type").Str
		switch kind {
		case "", "message":
			if (i != 0 && i != len(parts)-1) || item.Get("role").Str != "user" || len(items) > len(kinds) || !openAIReadableShadowTextOnly(item.Get("content")) || openAIWSHasOpaqueField(item, 0) {
				return nil, nil, false
			}
			goal = openAIWSExplicitGoal(item.Get("content"))
			items = append(items, json.RawMessage(item.Raw))
		case "function_call_output", "custom_tool_call_output":
			id := item.Get("call_id").Str
			if strings.TrimSpace(id) == "" || item.Get("output").Type == gjson.Null || !openAIReadableShadowTextOnly(item.Get("output")) || openAIWSHasOpaqueField(item, 0) {
				return nil, nil, false
			}
			for field := range item.Map() {
				switch field {
				case "type", "call_id", "output", "status", "id":
				default:
					return nil, nil, false
				}
			}
			kinds[r.toolKey(id)] = kind
			items = append(items, json.RawMessage(item.Raw))
		default:
			return nil, nil, false
		}
	}
	return items, kinds, goal
}

// A receipt uses the existing pending/finished CAS. It cannot be decoded as
// an encrypted-owner proof, a WS receipt, or an executable tool call. The
// same record on every member commits to the exact atomic batch and route.
func (d *openAIAgentRecoveryDelivery) httpReceipt(ctx context.Context) string {
	scope, ok := d.ctx.Value(openAIHTTPContinuityKey{}).(openAIHTTPContinuity)
	if !ok || scope.identity == "" || d.request.disallowLearning || d.request.omittedSource != nil || d.request.omitted400History ||
		len(d.request.items) != 0 {
		return ""
	}
	desktopID, allowed := d.service.httpContinuityPool(ctx, d.request)
	if !allowed || desktopID != d.httpDesktopID {
		return ""
	}
	kinds := make(map[string]string, len(d.tools))
	fingerprints := make(map[string]string, len(d.tools))
	for k, call := range d.tools {
		if !call.complete || (d.toolFinal != nil && !d.toolFinal[k]) {
			return ""
		}
		kinds[k] = call.kind + "_output"
		fingerprints[k] = call.fingerprint
	}
	delivery := openAIToolHash(d.pending) + openAIToolHash(fingerprints)
	route := encodeOpenAIAgentRecoveryBinding(d.binding)
	response := openAIToolHash(d.httpResponse)
	digest := openAIToolHash([]any{delivery, response, route, httpReceiptIdentity(scope.identity, desktopID), d.request.shadowModel, kinds})
	return "http:" + delivery + ":" + response + ":" + digest + ":" + route
}

// A fast consumer can arrive between the terminal write and Redis commit.
// Only the same pending delivery may settle. A failure, disappearance or
// replacement cannot authorize a retry. Normal reads need just one pipeline.
func awaitOpenAIToolReceipts(ctx context.Context, reader openAIToolBatchReader, keys []string, prefix string) (map[string]string, error) {
	var token string
	for pause := 5 * time.Millisecond; ; pause = min(2*pause, 100*time.Millisecond) {
		records, err := reader.GetOpenAIToolProvenanceBatch(ctx, keys)
		if err != nil {
			return nil, openAIAgentRecoveryError("store_unavailable")
		}
		waiting := false
		for _, raw := range records {
			if strings.HasPrefix(raw, "pending:") {
				if token != "" && token != raw {
					return nil, openAIAgentRecoveryError("owner_conflict")
				}
				token, waiting = raw, true
			} else if !strings.HasPrefix(raw, prefix) {
				return nil, nil
			}
		}
		if !waiting {
			if token != "" && !strings.HasPrefix(records[keys[0]], prefix+openAIToolHash(token)) {
				return nil, openAIAgentRecoveryError("owner_conflict")
			}
			return records, nil
		}
		select {
		case <-ctx.Done():
			return nil, openAIAgentRecoveryError("delivery_pending")
		case <-time.After(pause):
		}
	}
}

func openAIHTTPReceiptOwner(proofs, kinds, fingerprints map[string]string, identity, model, previous string) (openAIAgentRecoveryBinding, bool) {
	var zero openAIAgentRecoveryBinding
	if len(proofs) == 0 || len(proofs) != len(kinds) {
		return zero, false
	}
	var receipt string
	for key := range kinds {
		raw := proofs[key]
		if !strings.HasPrefix(raw, "http:") || len(raw) > OpenAIToolProvenanceMaxBytes || (receipt != "" && raw != receipt) {
			return zero, false
		}
		receipt = raw
	}
	parts := strings.SplitN(receipt, ":", 5)
	if len(parts) != 5 || len(parts[1]) != 128 || len(parts[2]) != 64 ||
		(fingerprints != nil && parts[1][64:] != openAIToolHash(fingerprints)) ||
		(previous != "" && openAIToolHash(previous) != parts[2]) ||
		parts[3] != openAIToolHash([]any{parts[1], parts[2], parts[4], identity, model, kinds}) {
		return zero, false
	}
	owner, found, err := decodeOpenAIAgentRecoveryBinding(parts[4])
	return owner, err == nil && found && encodeOpenAIAgentRecoveryBinding(owner) == parts[4]
}

// The submitted pointer must identify the very same completed batch. Check
// the shared account directly to avoid trusting an obsolete node-local hit.
func (s *OpenAIGatewayService) checkHTTPRepairPointer(ctx context.Context, r *openAIAgentRecoveryRequest, previous string, accountID int64) error {
	user, key, found, err := s.getOpenAIWSStateStore().GetHTTPResponseOwner(ctx, r.groupID, previous)
	if err != nil {
		return openAIAgentRecoveryError("store_unavailable")
	}
	if !found || user != r.userID || key != r.keyID {
		return openAIAgentRecoveryError("owner_unavailable")
	}
	return s.checkSharedResponseAccount(ctx, r.groupID, previous, accountID)
}

func (s *OpenAIGatewayService) claimHTTPRepair(ctx context.Context, r *openAIAgentRecoveryRequest, a *Account, body []byte) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	p, err := s.settingService.GetOpenAIWSContinuity(ctx)
	if err != nil || !p.HTTPRecovery || !s.settingService.IsOpenAI409OmitEncryptedHistoryEnabled(ctx) ||
		!r.omittedHistory || r.owner == nil || !sameOpenAIAgentRecoveryRoute(*r.owner, r.httpRepair.owner) {
		return openAIAgentRecoveryError("route_changed")
	}
	id, allowed := s.httpContinuityRoute(a, r.model)
	if !allowed || id != r.httpRepair.desktopID {
		return openAIAgentRecoveryError("route_changed")
	}
	if poolID, ok := s.httpContinuityPool(ctx, r); !ok || poolID != id {
		return openAIAgentRecoveryError("route_changed")
	}
	if previous := r.httpRepair.previous; previous != "" {
		if err := s.checkHTTPRepairPointer(ctx, r, previous, r.httpRepair.owner.accountID); err != nil {
			return err
		}
	}
	keys := make([]string, 0, len(r.httpRepair.proofs))
	for key := range r.httpRepair.proofs {
		keys = append(keys, key)
	}
	if err := s.claimContinuity(ctx, r, keys, r.httpRepair.proofs, body); err != nil {
		return err
	}
	logger.FromContext(ctx).Info("openai.http_continuity", zap.String("repair_outcome", "admitted"), zap.Int("claims", len(keys)))
	return nil
}
