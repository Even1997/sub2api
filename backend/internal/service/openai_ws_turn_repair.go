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
	if !h.ready || h.anchor != r.completedBridge || previous == "" ||
		h.anchor != openAIWSBridgeAnchor(r.request, a, previous) ||
		gjson.GetBytes(before, "previous_response_id").Str != previous ||
		!openAIWSContinuityFrame(source) || !openAIWSContinuityFrame(before) ||
		!utf8.Valid(source) || openAIWSHasOpaqueField(gjson.GetBytes(source, "input"), 0) ||
		openAIAgentRecoveryInputDigest(source) != openAIAgentRecoveryInputDigest(before) ||
		openAI409ControlsDigest(source) != openAI409ControlsDigest(before) {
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
	if err != nil || !removed || !openAIWSContinuityFrame(root) || gjson.GetBytes(root, "previous_response_id").Exists() {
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
}

func (r *openAIWSAgentRecovery) claimRepair(ctx context.Context, payload []byte) error {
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

// A client may resend just the outputs after a lost acknowledgement, even
// without another window change. Paired history in a later task is not a
// second submission. A new socket can also resend an old result after an
// unrelated successful turn. A call/result pair alone can also be a resend,
// so exempt only historical pairs followed by a new readable user turn.
func (s *OpenAIGatewayService) checkReplayedResults(ctx context.Context, scope *openAIAgentRecoveryRequest, source []byte) error {
	p := wsContinuity(ctx)
	// A retry need not repeat optional transport fields such as store.
	// Eligibility for a *new* repair must never exempt a duplicate result.
	if !p.turn || !scope.toolResult || !p.matches(scope) {
		return nil
	}
	return s.checkSubmittedToolResults(ctx, scope, source)
}

func (s *OpenAIGatewayService) checkSubmittedToolResults(ctx context.Context, scope *openAIAgentRecoveryRequest, source []byte) error {
	var keys, current []string
	paired := make(map[string]string)
	parseRawJSONView(source).Get("input").ForEach(func(_, item gjson.Result) bool {
		kind, id := item.Get("type").Str, item.Get("call_id").Str
		switch kind {
		case "", "message":
			if item.Get("role").Str == "user" && openAI409ReadableText(item.Get("content")) {
				current = current[:0]
			}
		case "function_call", "custom_tool_call":
			paired[id] = kind + "_output"
		case "function_call_output", "custom_tool_call_output":
			if id != "" {
				if paired[id] == kind {
					current = append(current, id)
				} else {
					keys = append(keys, scope.toolKey(id))
				}
			}
			delete(paired, id)
		}
		return true
	})
	for _, id := range current {
		keys = append(keys, scope.toolKey(id))
	}
	if len(keys) == 0 {
		return nil
	}
	cache, ok := s.cache.(openAIWSRepairCache)
	if !ok {
		return openAIAgentRecoveryError("store_unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	used, err := cache.HasOpenAIWSRepair(ctx, keys)
	if err != nil {
		return openAIAgentRecoveryError("store_unavailable")
	}
	if used {
		return openAIRecoveryDiagnosticError("tool_already_submitted", "tool_duplicate", scope)
	}
	return nil
}
