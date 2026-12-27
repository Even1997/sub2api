package service

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// Only completed calls, their response ID and route fingerprint go in the
// sealed batch. The cache never needs the original prompt or tool results.
type openAIWSCallBatch struct {
	Response string
	Route    string
	Calls    []json.RawMessage
	Expires  int64
}

func (s *OpenAIGatewayService) wsCallCipher() cipher.AEAD {
	return s.recoveryCipher("sub2api/ws-tool-reconnect/v1")
}

func (s *OpenAIGatewayService) recoveryCipher(purpose string) cipher.AEAD {
	if s.cfg == nil || len(strings.TrimSpace(s.cfg.JWT.Secret)) < 32 {
		return nil
	}
	key, err := hkdf.Key(sha256.New, []byte(s.cfg.JWT.Secret), nil, purpose, 32)
	if err != nil {
		return nil
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil
	}
	return aead
}

func (d *openAIAgentRecoveryDelivery) localToolReceipt(key string) string {
	return "local:" + openAIToolHash(d.pending) + openAIToolHash([]string{key, d.tools[key].fingerprint})
}

// A client may append a new message to a result batch. Every result must
// still consume exactly one receipt from the immediately preceding delivery.
func (d *openAIAgentRecoveryDelivery) completeQuotaSubmission(source, payload []byte, proofs map[string]string, h *openAIWSLocalHistory) []byte {
	if len(proofs) == 0 || len(proofs) != len(d.tools) || len(proofs) != len(d.wsToolReceipts) {
		return nil
	}
	// Derive only the compatibility edits that the ingress makes. A
	// changed result or prompt must never pass as a metadata change.
	if !openAIEncryptedJSONUnambiguous(source) || !openAIEncryptedJSONUnambiguous(payload) {
		return nil
	}
	clean, _, err := normalizeOpenAIOAuthResponsesCompatibilityBody(source)
	if err != nil {
		return nil
	}
	clean, _, err = sanitizeOpenAIResponsesInputItemIDs(clean)
	if err != nil {
		return nil
	}
	actual := openAIAgentRecoveryInputDigest(payload)
	if actual == ([32]byte{}) || (actual != openAIAgentRecoveryInputDigest(clean) && actual != openAIAgentRecoveryInputDigest(source)) {
		return nil
	}
	normalized, err := normalizeOpenAIWSOAuthInput(clean, h.committed[h.outputStart:])
	if err != nil {
		return nil
	}
	items := parseRawJSONView(normalized).Get("input").Array()
	if len(items) > len(h.committed) {
		prefix := make([]json.RawMessage, len(h.committed))
		for i := range prefix {
			prefix[i] = json.RawMessage(items[i].Raw)
		}
		if openAIWSRawItemsHasPrefix(prefix, h.committed) {
			items = items[len(prefix):]
		}
	}
	seen := make(map[string]bool, len(proofs))
	for _, item := range items {
		switch item.Get("type").Str {
		case "function_call_output", "custom_tool_call_output":
			key := d.request.toolKey(item.Get("call_id").Str)
			if seen[key] || !strings.HasPrefix(proofs[key], "local:") || proofs[key] != d.wsToolReceipts[key] ||
				!d.tools[key].complete || d.tools[key].kind+"_output" != item.Get("type").Str || item.Get("output").Type == gjson.Null {
				return nil
			}
			seen[key] = true
		case "", "message":
			if !openAIWSPlainItem([]byte(item.Raw)) || !openAI409ReadableText(item.Get("content")) {
				return nil
			}
		default:
			return nil
		}
	}
	if len(seen) != len(proofs) {
		return nil
	}
	return normalized
}

func (d *openAIAgentRecoveryDelivery) submittedWSReceipts(source []byte) map[string]string {
	var used map[string]string
	for _, item := range parseRawJSONView(source).Get("input").Array() {
		kind, id := item.Get("type").Str, item.Get("call_id").Str
		if kind != "function_call_output" && kind != "custom_tool_call_output" {
			continue
		}
		for _, alias := range appendToolResultIDs(nil, id, codexToolPairID(kind, id), "") {
			key := d.request.toolKey(alias)
			if receipt := d.wsToolReceipts[key]; receipt != "" {
				if used == nil {
					used = make(map[string]string)
				}
				used[key] = receipt
			}
		}
	}
	return used
}

// Authenticate the entire set of scoped receipts. Subsets, mixed generations
// and copied ciphertext from another session cannot be opened.
func wsCallAAD(p openAIWSContinuity, model string, receipts map[string]string) []byte {
	return []byte(openAIToolHash([]any{p.identity, model, receipts}))
}

func (r *openAIWSAgentRecovery) sealReconnectCalls(response string) {
	d, h, p := r.request.delivery, &r.localHistory, wsContinuity(r.ctx)
	if !h.reconnect || !p.matches(r.request) || h.pending == nil || h.clientModel == "" ||
		response == "" || len(d.tools) == 0 || len(d.tools) > 64 || !d.toolTerminal || d.toolInvalid ||
		!d.toolAnchorsValid || len(d.toolAnchors) > 0 || len(d.keys) > 0 || len(d.request.outputs) > 0 ||
		d.request.shadowObservation != nil || d.request.protectsDispatch() || d.request.disallowLearning {
		return
	}
	if live := r.service.settingService.openAIWSContinuityPolicy(r.ctx); !live.HistoryRecovery || !live.TurnRecovery {
		return
	}
	output := h.output.final
	if output == nil {
		if len(h.output.pending) != 0 {
			return
		}
		output = h.output.items
	}
	aead := r.service.wsCallCipher()
	if aead == nil {
		return
	}
	batch := openAIWSCallBatch{Response: response, Route: encodeOpenAIAgentRecoveryBinding(d.binding), Expires: time.Now().Add(OpenAIReadableShadowTTL).Unix()}
	receipts := make(map[string]string, len(d.tools))
	var first string
	size := 0
	for _, raw := range output {
		item := gjson.ParseBytes(raw)
		kind := item.Get("type").Str
		if kind != "function_call" && kind != "custom_tool_call" {
			continue
		}
		size += len(raw)
		if size > OpenAIToolProvenanceMaxBytes || !openAIEncryptedJSONUnambiguous(raw) || openAIWSHasOpaqueField(item, 0) {
			return
		}
		for field := range item.Map() {
			switch field {
			case "type", "id", "status", "name", "namespace", "call_id", "arguments", "input":
			default:
				return
			}
		}
		id := item.Get("call_id").Str
		key := d.request.toolKey(id)
		call := d.tools[key]
		fp, ok := openAIToolFingerprint(item)
		observed := r.pendingTools[d.request.model+"\x00"+id]
		if !ok || !call.complete || call.fingerprint != fp || receipts[key] != "" ||
			(d.toolFinal != nil && !d.toolFinal[key]) || observed.conflicted || observed.fingerprint != fp {
			return
		}
		if first == "" {
			first = key
		}
		receipts[key] = d.localToolReceipt(key)
		batch.Calls = append(batch.Calls, raw)
	}
	if len(receipts) != len(d.tools) {
		return
	}
	raw, err := json.Marshal(batch)
	if err != nil {
		return
	}
	// One envelope per batch, under the same pending -> completed CAS as
	// the original receipt. Oversize batches retain same-socket support.
	sealed := aead.Seal(nil, nil, raw, wsCallAAD(p, h.clientModel, receipts))
	encoded := base64.RawStdEncoding.EncodeToString(sealed)
	if len(receipts[first])+1+len(encoded) <= OpenAIToolProvenanceMaxBytes {
		d.wsBatchKey, d.wsBatchSeal = first, encoded
	}
}

func (s *OpenAIGatewayService) openWSCallBatch(p openAIWSContinuity, proofs map[string]string) (openAIWSCallBatch, bool) {
	var batch openAIWSCallBatch
	var encoded string
	receipts := make(map[string]string, len(proofs))
	for key, raw := range proofs {
		if !strings.HasPrefix(raw, "local:") || len(raw) > OpenAIToolProvenanceMaxBytes {
			return batch, false
		}
		base, seal, found := strings.Cut(raw, ".")
		receipts[key] = base
		if found {
			if encoded != "" || seal == "" {
				return batch, false
			}
			encoded = seal
		}
	}
	aead := s.wsCallCipher()
	if encoded == "" || aead == nil {
		return batch, false
	}
	sealed, err := base64.RawStdEncoding.DecodeString(encoded)
	if err != nil {
		return batch, false
	}
	raw, err := aead.Open(nil, nil, sealed, wsCallAAD(p, p.initial.shadowModel, receipts))
	if err != nil || json.Unmarshal(raw, &batch) != nil {
		return batch, false
	}
	return batch, batch.Expires > time.Now().Unix() && len(batch.Calls) == len(proofs)
}

func (s *OpenAIGatewayService) restoreWSReconnectCalls(ctx context.Context, c *gin.Context, body []byte, p openAIWSContinuity) (context.Context, []byte, bool, error) {
	r := p.initial
	n := r.diagnostics.tools
	if n.calls != 0 || n.results == 0 ||
		r.lookupErr != nil || r.conflict || r.owner != nil || len(r.items) > 0 || r.shadowObservation != nil ||
		r.dispatch != nil || r.disallowLearning || !openAIWSContinuityFrame(body) || !utf8.Valid(body) {
		return ctx, body, false, nil
	}
	root := parseRawJSONView(body)
	input := root.Get("input")
	if n.results > 64 {
		return ctx, body, false, openAIRecoveryDiagnosticError("owner_conflict", "tool_invalid", r)
	}
	if n.invalid+n.duplicate+n.incomplete != 0 {
		_, reason := inspectOpenAIWSCompletedTools(body)
		return ctx, body, false, openAIRecoveryDiagnosticError("owner_conflict", reason, r)
	}
	items, kinds, goal := openAIReportedOutputs(r, input)
	reader, ok := s.cache.(openAIToolBatchReader)
	if !ok || !input.IsArray() || len(kinds) != n.results {
		return ctx, body, false, nil
	}
	checkCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if _, err := s.checkSubmittedToolResults(checkCtx, r, body, false); err != nil {
		return ctx, body, false, err
	}
	keys := slices.Collect(maps.Keys(kinds))
	proofs, err := awaitOpenAIToolReceipts(checkCtx, reader, keys, "local:")
	if err != nil {
		return ctx, body, false, err
	}
	batch, valid := s.openWSCallBatch(p, proofs)
	if !valid {
		return ctx, body, false, openAIRecoveryDiagnosticError("owner_conflict", "tool_unpaired", r)
	}
	owner, found, err := decodeOpenAIAgentRecoveryBinding(batch.Route)
	previous := root.Get("previous_response_id")
	if err != nil || !found || (previous.Exists() && previous.Str != batch.Response) ||
		p.identity != CyberSessionExplicitBlockKey(r.keyID, c, body) {
		return ctx, body, false, openAIAgentRecoveryError("owner_conflict")
	}
	if err := s.checkSharedResponseAccount(checkCtx, r.groupID, batch.Response, owner.accountID); err != nil {
		return ctx, body, false, err
	}
	if !goal && (len(items) != n.results || !openAIExplicitInstructionGoal(root.Get("instructions"))) {
		return ctx, body, false, openAIRecoveryDiagnosticError("tool_goal_required", "task_missing", r)
	}
	start := 0
	if !strings.HasSuffix(gjson.GetBytes(items[0], "type").Str, "_output") {
		start = 1
	}
	items = slices.Insert(items, start, batch.Calls...)
	clean, err := setOpenAIWSPayloadInputSequence(body, items, true)
	if err != nil {
		return ctx, body, false, openAIAgentRecoveryError("readable_history_unsupported")
	}
	// The operation already ran. Supply a non-executable transcript, then
	// re-run recovered-turn admission and claim every result before writing.
	clean, err = projectOpenAIWSCompletedTools(clean)
	if err != nil {
		return ctx, body, false, openAIRecoveryDiagnosticError("owner_conflict", "tool_unpaired", r)
	}
	clean, err = sjson.DeleteBytes(clean, "previous_response_id")
	if err != nil || len(clean) > openAIWSLocalHistoryLimit {
		return ctx, body, false, openAIAgentRecoveryError("readable_history_unsupported")
	}
	next := s.WithOpenAIWSAgentRecovery(WithRecoveredContextPrivacy(ctx), c, clean, r.session, r.model)
	repaired := openAIAgentRecoveryFromContext(next)
	repaired.owner, repaired.disableOwnerBinding = &owner, false
	repaired.historyRepair = &openAIWSHistoryRepair{receipts: proofs, response: batch.Response}
	repaired.omittedHistory = true
	repaired.inputDigest = openAIAgentRecoveryInputDigest(clean)
	repaired.replayControlsDigest = openAI409ControlsDigest(clean)
	repaired.controlFingerprints = openAI409FingerprintControls(clean)
	return next, clean, true, nil
}
