package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

// Single-use permission for one pointer change on this socket. No client
// field can grant it. Bind the entire frame, including model and control fields.
type openAIWSTurnRepair struct {
	anchor                openAIWSBridgeResponseAnchor
	source, payload, wire [32]byte
	proofs                map[string]string
	reason                string
}

func (r *openAIWSAgentRecovery) prepareTurnRepair(a *Account, source, before, withoutPrevious []byte, reason string) ([]byte, error) {
	if r == nil {
		return withoutPrevious, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pointerDrop = reason
	p := wsContinuity(r.ctx)
	if !r.continuity || !p.turn || (reason != "window_changed" && reason != "non_input_changed") ||
		r.finish != nil || r.turnRepair != nil || r.readable != nil || r.protected != nil ||
		!p.matches(r.request) || p.identity != CyberSessionExplicitBlockKey(r.request.keyID, r.c, source) ||
		!r.service.continuityRoute(a, r.request.model) {
		return withoutPrevious, nil
	}
	h := &r.localHistory
	previous := gjson.GetBytes(source, "previous_response_id").Str
	lite := isOpenAIResponsesLiteWebSocketPayload(source)
	if !h.ready || h.anchor != r.completedBridge || previous == "" ||
		h.anchor != openAIWSBridgeAnchor(r.request, a, previous) ||
		gjson.GetBytes(before, "previous_response_id").Str != previous ||
		!openAIWSStatelessFrame(source) || !openAIWSStatelessFrame(before) || lite != isOpenAIResponsesLiteWebSocketPayload(before) ||
		!utf8.Valid(source) || openAIWSHasOpaqueField(gjson.GetBytes(source, "input"), 0) ||
		openAIAgentRecoveryInputDigest(source) != openAIAgentRecoveryInputDigest(before) {
		return withoutPrevious, nil
	}
	// After a quota switch the first full create may have different defaults.
	// Only a same-window text delta may use the Lite control projection.
	controls := source
	if lite {
		if reason != "non_input_changed" || !openAIWSQuotaText(source) {
			return withoutPrevious, nil
		}
		var err error
		controls, _, err = normalizeOpenAIResponsesLiteToolsPayload(source)
		if err != nil || openAIAgentRecoveryInputDigest(controls) != openAIAgentRecoveryInputDigest(source) {
			return withoutPrevious, nil
		}
	}
	if openAI409ControlsDigest(controls) != openAI409ControlsDigest(before) {
		return withoutPrevious, nil
	}
	if model := gjson.GetBytes(source, "model"); model.Exists() && model.Str != h.clientModel {
		return withoutPrevious, nil
	}
	if session := explicitOpenAIRequestSessionID(r.c, source); session != "" {
		hash, _ := deriveOpenAISessionHashes(session)
		if hash != h.anchor.session {
			return withoutPrevious, nil
		}
	}
	// Build the only allowed root independently of the existing replay
	// collector. Do not bless the collector's output by hashing it directly.
	root, removed, err := dropPreviousResponseIDFromRawPayload(before)
	if err != nil || !removed || !openAIWSStatelessFrame(root) || gjson.GetBytes(root, "previous_response_id").Exists() {
		return withoutPrevious, nil
	}
	if reason == "window_changed" {
		// Normalize only a complete new task. The original frame includes
		// the stale pointer, so it is deliberately not an independent root.
		if clean, ok := openAIWSDelegationRoot(root); ok {
			root = clean
		}
	}
	delta, ok := openAIWSPlainItems(root)
	if !ok || len(delta) == 0 {
		return withoutPrevious, nil
	}
	var proofs map[string]string
	if reason == "non_input_changed" {
		// Same window: only an exact, complete local prefix may be replayed.
		if openAIWSRawPayloadHasToolCallOutput(withoutPrevious) || !openAI409HasReadableIntent(source) {
			return withoutPrevious, nil
		}
		all := delta
		if !openAIWSRawItemsHasPrefix(delta, h.committed) {
			all = combineOpenAIWSReplayItems(h.committed, delta)
		}
		root, err = setOpenAIWSPayloadInputSequence(root, all, true)
		if err != nil {
			return withoutPrevious, nil
		}
		if openAIAgentRecoveryInputDigest(root) != openAIAgentRecoveryInputDigest(withoutPrevious) &&
			!openAIWSOnlyMissingAssistantMessages(withoutPrevious, h.committed, delta) {
			return withoutPrevious, nil
		}
	} else {
		// A new window never inherits earlier instructions or conversation.
		// A complete current task may stand on its own. Output-only deltas
		// can import only the immediately preceding, delivered tool batch.
		all, ids, why := r.windowItems(delta, source)
		if why != "" {
			if why == "task_missing" {
				return nil, openAIRecoveryDiagnosticError("tool_goal_required", why, r.request)
			}
			r.repairFailure = why
			return withoutPrevious, nil
		}
		if len(ids) != 0 {
			proofs = r.batchReceipts(ids)
			if proofs == nil {
				return nil, openAIRecoveryDiagnosticError("owner_conflict", "tool_provenance_changed", r.request)
			}
			root, err = setOpenAIWSPayloadInputSequence(root, all, true)
		}
	}
	if err != nil || len(root) > openAIWSLocalHistoryLimit || openAI409ControlsDigest(root) != openAI409ControlsDigest(before) {
		return withoutPrevious, nil
	}
	if _, why := inspectOpenAIWSCompletedTools(root); why != "" {
		r.repairFailure = why
		return withoutPrevious, nil
	}
	r.turnRepair = &openAIWSTurnRepair{anchor: h.anchor, wire: h.wire, source: sha256.Sum256(source),
		payload: sha256.Sum256(root), proofs: proofs, reason: reason}
	return root, nil
}

// Depending on the socket, the transport collector retains only tool calls
// or drops untyped assistant messages. Compare the exact delta and all
// retained history in order. Only completed local messages can fill gaps.
func openAIWSOnlyMissingAssistantMessages(payload []byte, history, delta []json.RawMessage) bool {
	actual, exists, err := openAIWSExtractNormalizedInputSequence(payload)
	if err != nil || !exists || len(actual) < len(delta) {
		return false
	}
	n := len(actual) - len(delta)
	if !openAIWSRawItemsHasPrefix(actual[n:], delta) {
		return false
	}
	prefix := actual[:n]
	for i, raw := range history {
		if openAIWSRawItemsHasPrefix(prefix, history[i:i+1]) {
			prefix = prefix[1:]
			continue
		}
		item := gjson.ParseBytes(raw)
		if item.Get("role").Str != "assistant" || (item.Get("type").Exists() && item.Get("type").Str != "message") {
			return false
		}
	}
	return len(prefix) == 0
}

// Codex can retain standalone thread context across windows (#9214). An
// ordinary missing call ID must never be accepted as a delegation. Require
// a separate task before converting these items to unverified client text.
func openAIWSDelegationRoot(root []byte) ([]byte, bool) {
	if !hasStandaloneClientTask(root) {
		return nil, false
	}
	var task, delegation bool
	for _, item := range gjson.GetBytes(root, "input").Array() {
		if item.Get("type").Str == "function_call_output" {
			name := item.Get("name").Str
			if (name != "create_thread" && name != "send_message_to_thread") ||
				item.Get("retain_across_windows").Type != gjson.True || !IsOpenAIStandaloneClientContext(item) {
				return nil, false
			}
			delegation = true
		} else if item.Get("role").Str == "user" {
			task = openAIWSExplicitGoal(item.Get("content"))
		}
	}
	if !task || !delegation {
		return nil, false
	}
	clean, why := NormalizeOpenAIClientToolInputs(root, root)
	return clean, why == ""
}

func (r *openAIWSAgentRecovery) windowItems(delta []json.RawMessage, source []byte) ([]json.RawMessage, []string, string) {
	var goal bool
	var outputs, supplied []json.RawMessage
	var prefix []json.RawMessage
	for _, raw := range delta {
		item := gjson.ParseBytes(raw)
		switch item.Get("type").Str {
		case "", "message":
			if len(outputs) > 0 || len(supplied) > 0 {
				return nil, nil, "message_order"
			}
			// A past question followed by its assistant answer is not a new task.
			goal = item.Get("role").Str == "user" && openAIWSExplicitGoal(item.Get("content"))
			prefix = append(prefix, raw)
		case "function_call", "custom_tool_call":
			if len(outputs) > 0 {
				return nil, nil, "tool_order"
			}
			supplied = append(supplied, raw)
		case "function_call_output", "custom_tool_call_output":
			if item.Get("output").Type == gjson.Null {
				return nil, nil, "tool_invalid"
			}
			outputs = append(outputs, raw)
		default:
			return nil, nil, "unknown_item"
		}
	}
	if len(outputs) == 0 {
		if !goal || len(supplied) != 0 {
			return nil, nil, "readable_intent_missing"
		}
		return delta, nil, ""
	}
	calls, ids, reason := r.deliveredBatch(outputs, supplied)
	if reason != "" {
		return nil, nil, reason
	}
	// Do not guess missing instructions from a previous window. Codex may
	// send the current task in instructions together with a result-only delta.
	if !goal && (len(prefix) != 0 || !openAIExplicitInstructionGoal(gjson.GetBytes(source, "instructions"))) {
		return nil, nil, "task_missing"
	}
	return combineOpenAIWSReplayItems(combineOpenAIWSReplayItems(prefix, calls), outputs), ids, ""
}

// Standard agent identity prompts are not task summaries.
func openAIExplicitInstructionGoal(instructions gjson.Result) bool {
	text := strings.ToLower(strings.TrimSpace(instructions.Str))
	return instructions.Type == gjson.String && openAIWSExplicitGoal(instructions) &&
		!strings.HasPrefix(text, "you are codex") && !strings.HasPrefix(text, "you are chatgpt") &&
		!strings.HasPrefix(text, "you are a helpful assistant")
}

func (r *openAIWSAgentRecovery) deliveredBatch(outputs, supplied []json.RawMessage) ([]json.RawMessage, []string, string) {
	h := &r.localHistory
	var calls []json.RawMessage
	var ids []string
	expected := make(map[string]string, len(outputs))
	for _, raw := range h.committed[h.outputStart:] {
		call := gjson.ParseBytes(raw)
		kind := call.Get("type").Str
		if kind != "function_call" && kind != "custom_tool_call" {
			continue
		}
		id := call.Get("call_id").Str
		fp, ok := openAIToolFingerprint(call)
		proof, found := r.deliveredTools[h.anchor.model+"\x00"+id]
		if !ok || !found || proof.conflicted || proof.accountID != h.anchor.account ||
			proof.config != h.anchor.config || proof.fingerprint != fp {
			return nil, nil, "tool_proof_mismatch"
		}
		calls = append(calls, raw)
		ids = append(ids, id)
		expected[id] = kind + "_output"
	}
	if len(calls) != len(outputs) || len(calls) != len(r.pendingTools) ||
		(len(supplied) != 0 && (len(supplied) != len(calls) || !openAIWSRawItemsHasPrefix(supplied, calls))) {
		return nil, nil, "tool_batch_mismatch"
	}
	// Ask for a goal only when supplying it could actually fix the turn.
	for _, raw := range outputs {
		item := gjson.ParseBytes(raw)
		id := item.Get("call_id").Str
		if expected[id] != item.Get("type").Str {
			return nil, nil, "tool_batch_mismatch"
		}
		delete(expected, id)
	}
	return calls, ids, ""
}

func (r *openAIWSAgentRecovery) batchReceipts(ids []string) map[string]string {
	d := r.request.delivery
	if d == nil || len(ids) == 0 || len(d.wsToolReceipts) != len(ids) {
		return nil
	}
	for _, id := range ids {
		if d.wsToolReceipts[r.request.toolKey(id)] == "" {
			return nil
		}
	}
	return d.wsToolReceipts
}

func desktopResultOnlyFrame(source []byte) bool {
	input := parseRawJSONView(source).Get("input")
	if !input.IsArray() {
		return false
	}
	found := false
	input.ForEach(func(_, item gjson.Result) bool {
		kind := item.Get("type").Str
		found = (kind == "function_call_output" || kind == "custom_tool_call_output") && item.Get("call_id").Str != ""
		return found
	})
	return found
}

// Only the last completed batch on this socket can supply a missing pointer.
// Preserve the original client frame for admission, audit and unsent handling.
func (r *openAIWSAgentRecovery) anchorDesktopResults(a *Account, source, body []byte, window, model string) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	h, p := &r.localHistory, wsContinuity(r.ctx)
	items, ok := openAIWSPlainItems(source)
	if !ok || len(items) == 0 || !r.continuity || !p.turn || !p.matches(r.request) || !h.ready || !r.responsePublished ||
		r.finish != nil || r.readable != nil || r.protected != nil || r.request.delivery == nil ||
		h.anchor.response == "" || h.anchor != r.completedBridge || h.anchor != openAIWSBridgeAnchor(r.request, a, h.anchor.response) ||
		(window != "" && window != h.window) || model != h.clientModel ||
		gjson.GetBytes(source, "previous_response_id").Exists() || gjson.GetBytes(body, "previous_response_id").Exists() ||
		openAI409ControlsDigest(source) != openAI409ControlsDigest(body) ||
		p.identity != CyberSessionExplicitBlockKey(h.anchor.key, r.c, source) ||
		!openAIWSContinuityFrame(source) || !openAIWSContinuityFrame(body) ||
		openAIAgentRecoveryInputDigest(source) != openAIAgentRecoveryInputDigest(body) {
		return nil, openAIAgentRecoveryError("route_changed")
	}
	if session := explicitOpenAIRequestSessionID(r.c, source); session != "" {
		hash, _ := deriveOpenAISessionHashes(session)
		if hash != h.anchor.session {
			return nil, openAIAgentRecoveryError("route_changed")
		}
	}
	_, ids, why := r.deliveredBatch(items, nil)
	proofs := r.batchReceipts(ids)
	if why != "" || proofs == nil {
		return nil, openAIRecoveryDiagnosticError("owner_conflict", "tool_provenance_changed", r.request)
	}
	anchored, err := setPreviousResponseIDToRawPayload(body, h.anchor.response)
	if err != nil {
		return nil, err
	}
	r.turnRepair = &openAIWSTurnRepair{anchor: h.anchor, wire: h.wire, source: sha256.Sum256(source),
		payload: sha256.Sum256(anchored), proofs: proofs, reason: "desktop_missing_previous"}
	return anchored, nil
}

// Only native, still-authorized sockets may spend this exact projection.
// Check the shared owner for both explicit and inferred response IDs.
func (r *openAIWSAgentRecovery) verifyTurnRepair(ctx context.Context, account *Account, source, payload []byte, req *http.Request, mode string) error {
	p := r.turnRepair
	previous := r.request.previousResponseID
	if p.reason == "desktop_missing_previous" {
		if previous != "" || !r.service.IsOpenAIOAuthRoutedToPlugin(account) {
			return openAIAgentRecoveryError("route_changed")
		}
		previous = gjson.GetBytes(payload, "previous_response_id").Str
	}
	address := *req.URL
	address.Fragment = "agent-recovery-" + mode
	wire := openAIAgentRecoveryWireDigest(address.String(), req.Header, gjson.GetBytes(payload, "model").Str)
	if mode != "ctx_pool" || r.request.owner != nil || r.request.preservesHistory() || len(r.request.items) != 0 ||
		previous == "" || p.anchor != r.completedBridge || !r.localHistory.ready || p.anchor != r.localHistory.anchor ||
		p.anchor != openAIWSBridgeAnchor(r.request, account, previous) || wire != p.wire ||
		!r.service.continuityRoute(account, r.request.model) || !r.service.continuityStillAllowed(ctx, r.request, false) ||
		p.source != sha256.Sum256(source) || p.payload != sha256.Sum256(payload) {
		return openAIWSWireRefusal(ctx, "ws_projection_integrity", source, payload)
	}
	if err := r.service.checkOpenAIAgentRecoveryAccount(ctx, account); err != nil {
		return err
	}
	if err := r.service.checkSharedResponseAccount(ctx, r.request.groupID, previous, account.ID); err != nil {
		return err
	}
	r.request.previousResponseID = ""
	return nil
}

// A local sticky hit cannot authorize pointer removal after a shared change.
func (s *OpenAIGatewayService) checkSharedResponseAccount(ctx context.Context, groupID int64, previous string, accountID int64) error {
	if s.cache == nil {
		return openAIAgentRecoveryError("store_unavailable")
	}
	storeCtx, cancel := withOpenAIWSStateStoreRedisTimeout(ctx)
	defer cancel()
	owner, err := s.cache.GetSessionAccountID(storeCtx, groupID, openAIWSResponseAccountCacheKey(previous))
	if err != nil && !errors.Is(err, ErrStickySessionNotFound) {
		return openAIAgentRecoveryError("store_unavailable")
	}
	if owner != accountID {
		return openAIAgentRecoveryError("owner_unavailable")
	}
	return nil
}

// ErrOpenAIWSProofChanged means an expected proof or absence changed at claim time.
var ErrOpenAIWSProofChanged = errors.New("WS recovery tool proof changed")

// The registry contains only one-way, principal-scoped hashes. Never release
// a claim on write failure: the upstream may have accepted the bytes already.
type openAIWSRepairCache interface {
	ClaimOpenAIWSRepair(context.Context, []string, map[string]string, string, time.Duration) (bool, error)
	HasOpenAIWSRepair(context.Context, []string) (bool, error)
	HasAllOpenAIWSRepairs(context.Context, []string) (bool, error)
}

func (r *openAIWSAgentRecovery) verifyPairedBatch(ctx context.Context, a *Account, last *openAIAgentRecoveryDelivery, b *openAIPairedToolBatch, source, payload []byte) (map[string]string, error) {
	scope, h := r.request, &r.localHistory
	window := openAIWSPayloadCodexWindowID(source)
	if !h.ready || h.anchor != r.completedBridge || h.anchor.response == "" || h.anchor != openAIWSBridgeAnchor(scope, a, h.anchor.response) ||
		(window != "" && window != h.window) || (scope.shadowModel != "" && scope.shadowModel != h.clientModel) ||
		scope.owner != nil || scope.preservesHistory() || len(scope.items) != 0 ||
		!openAIWSContinuityFrame(source) || !openAIWSContinuityFrame(payload) || gjson.GetBytes(payload, "previous_response_id").Exists() ||
		openAIAgentRecoveryInputDigest(b.input) != openAIAgentRecoveryInputDigest(payload) ||
		wsContinuity(ctx).identity != CyberSessionExplicitBlockKey(scope.keyID, r.c, source) ||
		len(last.wsToolReceipts) != len(b.kinds) || len(last.tools) != len(b.kinds) {
		return nil, openAIRecoveryDiagnosticError("tool_already_submitted", "tool_duplicate", scope)
	}
	for _, id := range b.ids {
		key := scope.toolKey(id)
		proof := r.deliveredTools[scope.model+"\x00"+id]
		if proof.conflicted || proof.accountID != h.anchor.account || proof.config != h.anchor.config ||
			proof.fingerprint != b.fingerprints[key] || last.tools[key].fingerprint != proof.fingerprint || !strings.HasPrefix(last.wsToolReceipts[key], "local:") {
			return nil, openAIRecoveryDiagnosticError("tool_already_submitted", "tool_duplicate", scope)
		}
	}
	if !r.service.continuityStillAllowed(ctx, scope, false) {
		return nil, openAIAgentRecoveryError("route_changed")
	}
	if err := r.service.checkSharedResponseAccount(ctx, scope.groupID, h.anchor.response, a.ID); err != nil {
		return nil, err
	}
	return last.wsToolReceipts, nil
}

func (r *openAIWSAgentRecovery) claimRepair(ctx context.Context, payload []byte, pairedProofs map[string]string) error {
	scope := r.request
	var keys []string
	var proofs map[string]string
	kind := "client_history"
	if p := r.turnRepair; p != nil {
		kind, proofs = p.reason, p.proofs
		for key, raw := range proofs {
			if !strings.HasPrefix(raw, "local:") {
				var proof openAIToolProof
				if json.Unmarshal([]byte(raw), &proof) != nil {
					return openAIRecoveryDiagnosticError("owner_conflict", "tool_provenance_changed", scope)
				}
				if err := r.service.checkToolProof(ctx, proof); err != nil {
					return withOpenAIRecoveryDiagnostics(err, scope, "tool_provenance_changed")
				}
			}
			keys = append(keys, key)
		}
		if len(keys) == 0 {
			keys = append(keys, scope.toolKey(openAIToolHash([]any{"root", p.anchor.response, p.source})))
		}
	} else if pairedProofs != nil {
		kind, proofs = "paired_batch", pairedProofs
		for key := range proofs {
			keys = append(keys, key)
		}
	} else if p := scope.historyRepair; p != nil && p.receipts != nil {
		if scope.owner == nil || scope.delivery == nil || (!scope.canSwitchAccount() && !sameOpenAIAgentRecoveryRoute(scope.delivery.binding, *scope.owner)) {
			return openAIAgentRecoveryError("route_changed")
		}
		if err := r.service.checkSharedResponseAccount(ctx, scope.groupID, p.response, scope.owner.accountID); err != nil {
			return err
		}
		kind, proofs = "reconnect", p.receipts
		for key := range proofs {
			keys = append(keys, key)
		}
	} else if p := scope.historyRepair; p != nil {
		proofs = make(map[string]string, len(scope.toolProofs))
		for key, snapshot := range scope.toolProofs {
			proofs[key] = snapshot.raw
		}
		keys = append(keys, scope.toolKey(openAIToolHash([]any{"reported", p.source, scope.replayControlsDigest})))
	} else {
		return nil
	}
	if err := r.service.claimContinuity(ctx, scope, keys, proofs, payload); err != nil {
		return err
	}
	logger.FromContext(ctx).Info("openai.ws_continuity", zap.String("repair_kind", kind),
		zap.String("repair_outcome", "admitted"), zap.Int("claims", len(keys)))
	r.preventReplay()
	return nil
}

// Both transports consume the same per-call keys. A new connection or a
// transport change cannot turn an ambiguous send into another submission.
func (s *OpenAIGatewayService) claimContinuity(ctx context.Context, scope *openAIAgentRecoveryRequest, keys []string, proofs map[string]string, payload []byte) error {
	cache, ok := s.cache.(openAIWSRepairCache)
	if !ok {
		return openAIAgentRecoveryError("store_unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	claimed, err := cache.ClaimOpenAIWSRepair(ctx, keys, proofs, openAIToolHash(openAIAgentRecoveryInputDigest(payload)), OpenAIReadableShadowTTL)
	if errors.Is(err, ErrOpenAIWSProofChanged) {
		return openAIRecoveryDiagnosticError("owner_conflict", "tool_provenance_changed", scope)
	}
	if err != nil {
		return openAIAgentRecoveryError("store_unavailable")
	}
	if !claimed {
		return openAIRecoveryDiagnosticError("tool_already_submitted", "tool_duplicate", scope)
	}
	return nil
}

func (r *openAIWSAgentRecovery) unknownRepairResult() error {
	r.preventReplay()
	return openAIWSAgentRecoveryClose(openAIRecoveryDiagnosticError("result_unknown", "ws_result_unknown", r.request))
}

type openAIPairedToolBatch struct {
	kinds, fingerprints map[string]string
	ids                 []string
	input               []byte
}

// An old claim can be historical only before a complete new batch. Never
// skip unpaired results, a partial parallel batch or an unsubmitted prefix.
// The transport still has to verify delivery and claim the tail atomically.
func nextPairedToolBatch(scope *openAIAgentRecoveryRequest, source []byte) (*openAIPairedToolBatch, []string) {
	root := parseRawJSONView(source)
	if len(source) > openAIWSLocalHistoryLimit || !utf8.Valid(source) || !openAIEncryptedJSONUnambiguous(source) ||
		root.Get("previous_response_id").Exists() || root.Get("conversation").Exists() || openAIWSHasOpaqueField(root.Get("input"), 0) {
		return nil, nil
	}
	items := root.Get("input").Array()
	for i := len(items) - 1; i >= 0; i-- {
		if items[i].Get("role").Str == "user" && openAI409ReadableText(items[i].Get("content")) {
			items = items[i+1:]
			break
		}
	}
	var prior []string
	var batch *openAIPairedToolBatch
	pending := make(map[string]string)
	for _, item := range items {
		kind, id := item.Get("type").Str, item.Get("call_id").Str
		switch kind {
		case "", "message":
			if len(pending) != 0 || !openAIWSPlainItem([]byte(item.Raw)) {
				return nil, nil
			}
		case "function_call", "custom_tool_call":
			if len(pending) == 0 {
				if batch != nil {
					for key := range batch.kinds {
						prior = append(prior, key)
					}
				}
				batch = &openAIPairedToolBatch{kinds: make(map[string]string), fingerprints: make(map[string]string)}
			}
			fp, ok := openAIToolFingerprint(item)
			if !ok || len(batch.kinds) != len(pending) || len(pending) >= 64 {
				return nil, nil
			}
			key := scope.toolKey(id)
			pending[codexToolPairID(kind, id)] = key
			batch.ids = append(batch.ids, id)
			batch.kinds[key] = kind + "_output"
			batch.fingerprints[key] = fp
		case "function_call_output", "custom_tool_call_output":
			pair := codexToolPairID(kind, id)
			key := pending[pair]
			if key == "" || batch.kinds[key] != kind || !openAIWSPlainItem([]byte(item.Raw)) {
				return nil, nil
			}
			delete(pending, pair)
		default:
			return nil, nil
		}
	}
	if len(pending) != 0 || len(prior) == 0 {
		return nil, nil
	}
	return batch, prior
}

type openAIToolResultCheck struct {
	hasContext, unpaired bool
	next                 *openAIPairedToolBatch
}

// A retry need not repeat optional transport fields such as store. Eligibility
// for a new repair must never exempt a duplicate, even on a different socket.
func (s *OpenAIGatewayService) checkSubmittedToolResults(ctx context.Context, scope *openAIAgentRecoveryRequest, source []byte, allowNext bool) (openAIToolResultCheck, error) {
	var check openAIToolResultCheck
	var keys, current []string
	paired, refs := make(map[string]string), make(map[string]bool)
	seen := make(map[string]bool)
	var ambiguous, aliased bool
	parseRawJSONView(source).Get("input").ForEach(func(_, item gjson.Result) bool {
		kind, id := item.Get("type").Str, item.Get("call_id").Str
		switch {
		case kind == "" || kind == "message":
			if item.Get("role").Str == "user" && openAI409ReadableText(item.Get("content")) {
				current = current[:0]
			}
		case kind == "item_reference":
			check.hasContext = true
			refs[item.Get("id").Str] = true
		case isCodexToolCallContextItemType(kind) && !isCodexVideoCallItemType(kind):
			check.hasContext = true
			if id == "" {
				id = item.Get("id").Str
			}
			if kind != "function_call" && kind != "custom_tool_call" {
				// Shell, MCP and legacy tool calls use their literal ID.
				refs[id] = true
			} else if id != "" {
				pair := codexToolPairID(kind, id)
				if seen[pair] {
					ambiguous = true
					return false
				}
				seen[pair] = true
				paired[pair] = id
			}
		case kind == "function_call_output" || kind == "custom_tool_call_output":
			if id == "" {
				check.unpaired = true
				break
			}
			pair := codexToolPairID(kind, id)
			call := paired[pair]
			aliased = aliased || (call != "" && call != id)
			if call == "" && !refs[id] {
				check.unpaired = true
				keys = appendToolResultIDs(keys, id, pair, call)
			} else {
				current = appendToolResultIDs(current, id, pair, call)
			}
			delete(paired, pair)
			delete(refs, id)
		}
		return true
	})
	if ambiguous {
		return check, openAIRecoveryDiagnosticError("tool_pair_mismatch", "tool_duplicate", scope)
	}
	keys = append(keys, current...)
	for i, id := range keys {
		keys[i] = scope.toolKey(id)
	}
	if len(keys) == 0 {
		return check, nil
	}
	cache, ok := s.cache.(openAIWSRepairCache)
	if !ok {
		return check, openAIAgentRecoveryError("store_unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	used, err := cache.HasOpenAIWSRepair(ctx, keys)
	if err != nil {
		return check, openAIAgentRecoveryError("store_unavailable")
	}
	if !used {
		return check, nil
	}
	counts := scope.diagnostics.tools
	if allowNext && !check.unpaired && counts.results > 1 && counts.invalid == 0 && counts.duplicate == 0 && counts.incomplete == 0 {
		if batch, prior := nextPairedToolBatch(scope, source); batch != nil {
			all, err := cache.HasAllOpenAIWSRepairs(ctx, prior)
			if err != nil {
				return check, openAIAgentRecoveryError("store_unavailable")
			}
			if all {
				batch.input = source
				if aliased {
					// Derive the permitted alias projection from the original
					// frame. No cleanup, removal or reordering is allowed here.
					var body map[string]any
					if err := decodeOpenAIJSONUseNumber(source, &body); err != nil {
						return check, openAIAgentRecoveryError("wire_changed")
					}
					items, _ := body["input"].([]any)
					sanitizeOpenAIResponsesOrphanToolOutputs(body, items, false)
					aligned, _ := body["input"].([]any)
					if len(aligned) != len(items) {
						return check, openAIAgentRecoveryError("wire_changed")
					}
					batch.input, err = json.Marshal(body)
					if err != nil {
						return check, openAIAgentRecoveryError("wire_changed")
					}
				}
				check.next = batch
				return check, nil
			}
		}
	}
	return check, openAIRecoveryDiagnosticError("tool_already_submitted", "tool_duplicate", scope)
}

// Existing Redis keys are hashes of the issuer's literal ID. Look up both
// spellings without changing those keys or trusting an alias as a receipt.
func appendToolResultIDs(ids []string, id, pair, call string) []string {
	ids = append(ids, id)
	if pair != id {
		ids = append(ids, pair)
	}
	if call != "" && call != id && call != pair {
		ids = append(ids, call)
	}
	if _, suffix, ok := strings.Cut(pair, "_"); ok && (strings.HasPrefix(pair, "fc_") || strings.HasPrefix(pair, "ctc_")) {
		if legacy := "call_" + suffix; legacy != id && legacy != call {
			ids = append(ids, legacy)
		}
	}
	return ids
}
