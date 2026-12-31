package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

// Proofs contain hashes and delivery/route metadata. A native WS local receipt
// may additionally carry a sealed call batch, never plaintext arguments or results.
const OpenAIToolProvenanceMaxBytes = 32 * 1024

type OpenAIToolProvenanceCache interface {
	GetOpenAIToolProvenance(context.Context, string) (string, error)
	ReserveOpenAIToolProvenance(context.Context, string, string, time.Duration) error
	FinishOpenAIToolProvenance(context.Context, string, string, string, bool, time.Duration) error
}

type openAIToolAnchor struct {
	Owner    string `json:"owner"`
	EpochKey string `json:"epoch_key,omitempty"`
	Epoch    string `json:"epoch,omitempty"`
}

type openAIToolProof struct {
	Version         int                         `json:"version"`
	Call            string                      `json:"call"`
	Producer        string                      `json:"producer"`
	Delivery        string                      `json:"delivery"`
	PriorInput      string                      `json:"prior_input,omitempty"`
	PriorCount      int                         `json:"prior_count,omitempty"`
	Anchors         map[string]openAIToolAnchor `json:"anchors"`
	ShadowPrincipal string                      `json:"shadow_principal,omitempty"`
	ShadowTask      string                      `json:"shadow_task,omitempty"`
	ShadowDigest    string                      `json:"shadow_digest,omitempty"`
	ShadowEpoch     string                      `json:"shadow_epoch,omitempty"`
}

type openAIToolObservation struct {
	kind, fingerprint string
	complete          bool
}

// Only a fully checked batch can have the missing verdict. Diagnostic labels
// are for operators and never confer permission to omit a proof.
type openAIToolProofStatus uint8

const (
	openAIToolProofUnchecked openAIToolProofStatus = iota
	openAIToolProofRejected
	openAIToolProofMissing
	openAIToolProofVerified
)

type openAIToolProofSnapshot struct {
	unverified bool
	raw        string
	proof      openAIToolProof
}

type openAIToolLocalRecord struct {
	raw   string
	until time.Time
}

func openAIToolHash(value any) string {
	raw, _ := json.Marshal(value)
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

func (r *openAIAgentRecoveryRequest) toolKey(id string) string {
	// The forward model is the authoritative current-turn scope. Raw WS
	// frames may omit model after a successful selection; shadowModel is an
	// optional input field for shadow lookup, not a second tool-proof scope.
	return r.shadowPrincipal() + ":" + openAIToolHash([]any{"tool-v1", r.userID, r.keyID, r.groupID, r.session, r.model, id})
}

func openAIToolFingerprint(item gjson.Result) (string, bool) {
	kind := item.Get("type").String()
	if kind != "function_call" && kind != "custom_tool_call" {
		return "", false
	}
	for _, field := range []string{"call_id", "name"} {
		if item.Get(field).Type != gjson.String || strings.TrimSpace(item.Get(field).String()) == "" {
			return "", false
		}
	}
	if item.Get("status").Exists() && item.Get("status").String() != "completed" {
		return "", false
	}
	field := "arguments"
	if kind == "custom_tool_call" {
		field = "input"
	}
	if item.Get(field).Type != gjson.String {
		return "", false
	}
	// Preserve exact argument/input bytes and every semantic extension. Only
	// provider item IDs/status are replay metadata; call_id is always bound.
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(item.Raw), &fields) != nil {
		return "", false
	}
	delete(fields, "id")
	delete(fields, "status")
	return openAIToolHash(fields), true
}

func (s *OpenAIGatewayService) toolProofGet(ctx context.Context, key string) (string, error) {
	if cache, ok := s.cache.(OpenAIToolProvenanceCache); ok {
		return cache.GetOpenAIToolProvenance(ctx, key)
	}
	if s.cache != nil {
		return "", openAIAgentRecoveryError("store_unavailable")
	}
	s.agentMessageRecovery.mu.Lock()
	defer s.agentMessageRecovery.mu.Unlock()
	r := s.agentMessageRecovery.toolProofs[key]
	if time.Now().After(r.until) {
		return "", nil
	}
	return r.raw, nil
}

func (s *OpenAIGatewayService) toolProofReserve(ctx context.Context, key, token string, ttl time.Duration) error {
	if cache, ok := s.cache.(OpenAIToolProvenanceCache); ok {
		return cache.ReserveOpenAIToolProvenance(ctx, key, token, ttl)
	}
	if s.cache != nil {
		return openAIAgentRecoveryError("store_unavailable")
	}
	s.agentMessageRecovery.mu.Lock()
	defer s.agentMessageRecovery.mu.Unlock()
	state := &s.agentMessageRecovery
	if state.toolProofs == nil {
		state.toolProofs = make(map[string]openAIToolLocalRecord)
	}
	for k, v := range state.toolProofs {
		if time.Now().After(v.until) {
			delete(state.toolProofs, k)
		}
	}
	old := state.toolProofs[key]
	if len(state.toolProofs) >= OpenAIProofRecordLimit(ttl) && old.raw == "" {
		return openAIAgentRecoveryError("store_unavailable")
	}
	// Even at capacity, reissuing an existing identity must revoke its old
	// proof. Rejecting before this update would leave the old grant usable.
	if old.raw != "" && old.raw != token {
		token = "conflict"
	}
	state.toolProofs[key] = openAIToolLocalRecord{raw: token, until: time.Now().Add(OpenAIReadableShadowTTL)}
	return nil
}

func (s *OpenAIGatewayService) toolProofFinish(ctx context.Context, key, token, record string, completed bool, ttl time.Duration) {
	if cache, ok := s.cache.(OpenAIToolProvenanceCache); ok {
		_ = cache.FinishOpenAIToolProvenance(ctx, key, token, record, completed, ttl)
		return
	}
	if s.cache != nil {
		return
	}
	s.agentMessageRecovery.mu.Lock()
	defer s.agentMessageRecovery.mu.Unlock()
	old := s.agentMessageRecovery.toolProofs[key]
	if old.raw != token || time.Now().After(old.until) {
		return
	}
	old.raw = "failed"
	if completed {
		old.raw = record
		old.until = time.Now().Add(ttl)
	}
	s.agentMessageRecovery.toolProofs[key] = old
}

// The no-shared-cache mode still needs association epochs. It never falls back
// after an error from a configured shared store.
func (s *OpenAIGatewayService) toolEpoch(ctx context.Context, key string) (string, error) {
	if epochs, ok := s.cache.(OpenAIAgentRecoveryEpochCache); ok {
		return epochs.GetOpenAIAgentRecoveryEpoch(ctx, key)
	}
	if s.cache != nil {
		return "", openAIAgentRecoveryError("store_unavailable")
	}
	s.agentMessageRecovery.mu.Lock()
	defer s.agentMessageRecovery.mu.Unlock()
	record := s.agentMessageRecovery.toolEpochs[key]
	if time.Now().After(record.until) {
		return "", nil
	}
	return record.raw, nil
}

func (s *OpenAIGatewayService) localToolEpoch(key, token string, finish, completed bool, ttl time.Duration) {
	s.agentMessageRecovery.mu.Lock()
	defer s.agentMessageRecovery.mu.Unlock()
	state := &s.agentMessageRecovery
	if state.toolEpochs == nil {
		state.toolEpochs = make(map[string]openAIToolLocalRecord)
	}
	for k, v := range state.toolEpochs {
		if time.Now().After(v.until) {
			delete(state.toolEpochs, k)
		}
	}
	old := state.toolEpochs[key]
	value := token
	if finish {
		if old.raw != token {
			return
		}
		value = "failed"
		if completed {
			value = "ready:" + token
		}
	} else {
		if len(state.toolEpochs) >= OpenAIProofRecordLimit(ttl) && old.raw == "" {
			return
		}
		if old.raw == "conflict" || (strings.HasPrefix(old.raw, "pending:") && old.raw != token) {
			value = "conflict"
		}
	}
	if !completed {
		ttl = OpenAIReadableShadowTTL
	}
	state.toolEpochs[key] = openAIToolLocalRecord{raw: value, until: time.Now().Add(ttl)}
}

// Snapshot the original task associations before a generation is sent. Missing
// provenance loses future recovery availability, not the ordinary generation.
func (s *OpenAIGatewayService) toolInputAnchors(ctx context.Context, r *openAIAgentRecoveryRequest) (map[string]openAIToolAnchor, bool) {
	anchors := make(map[string]openAIToolAnchor)
	for source := r; source != nil; source = source.omittedSource {
		if source == r.omittedSource && source.toolProofStatus == openAIToolProofMissing {
			// The original opaque records remain send-time fences only. The
			// new root cannot issue proofs on their behalf. Its own newly
			// delivered calls can still have socket-local evidence.
			break
		}
		for _, key := range source.keys {
			binding, ok := source.completedOwners[key]
			if !ok {
				return nil, false
			}
			anchor := openAIToolAnchor{Owner: encodeOpenAIAgentRecoveryBinding(binding)}
			for i, k := range source.keys {
				if k == key {
					if i >= len(source.items) {
						return nil, false
					}
					anchor.EpochKey = source.shadowEpochKey(source.items[i])
					break
				}
			}
			var err error
			anchor.Epoch, err = s.toolEpoch(ctx, anchor.EpochKey)
			if err != nil || !strings.HasPrefix(anchor.Epoch, "ready:pending:") {
				return nil, false
			}
			encoded := hex.EncodeToString(key[:])
			if old, exists := anchors[encoded]; exists && old != anchor {
				return nil, false
			}
			anchors[encoded] = anchor
		}
	}
	if len(anchors) > 64 {
		return nil, false
	}
	return anchors, true
}

func (s *OpenAIGatewayService) checkToolAnchors(ctx context.Context, anchors, checked map[string]openAIToolAnchor) error {
	if len(anchors) == 0 || len(anchors) > 64 {
		return openAIAgentRecoveryError("owner_conflict")
	}
	for key, anchor := range anchors {
		if prior, ok := checked[key]; ok {
			if prior != anchor {
				return openAIAgentRecoveryError("owner_conflict")
			}
			continue
		}
		var raw string
		if store, ok := s.cache.(OpenAIAgentRecoveryCache); ok {
			var err error
			raw, err = store.GetOpenAIAgentRecovery(ctx, key)
			if err != nil {
				return openAIAgentRecoveryError("store_unavailable")
			}
		} else if s.cache == nil {
			decoded, err := hex.DecodeString(key)
			if err != nil || len(decoded) != 32 {
				return openAIAgentRecoveryError("owner_conflict")
			}
			var digest [32]byte
			copy(digest[:], decoded)
			s.agentMessageRecovery.mu.Lock()
			b, found := s.agentMessageRecovery.bindings[digest]
			s.agentMessageRecovery.mu.Unlock()
			if !found || time.Now().After(b.expiresAt) || b.failed || b.conflicted || b.pending != "" {
				return openAIAgentRecoveryError("owner_conflict")
			}
			raw = encodeOpenAIAgentRecoveryBinding(b)
		} else {
			return openAIAgentRecoveryError("store_unavailable")
		}
		if raw != anchor.Owner {
			return openAIAgentRecoveryError("owner_conflict")
		}
		if anchor.EpochKey == "" {
			return openAIAgentRecoveryError("owner_conflict")
		}
		epoch, err := s.toolEpoch(ctx, anchor.EpochKey)
		if err != nil {
			return openAIAgentRecoveryError("store_unavailable")
		}
		if epoch != anchor.Epoch || !strings.HasPrefix(epoch, "ready:pending:") {
			return openAIAgentRecoveryError("owner_conflict")
		}
		if checked != nil {
			checked[key] = anchor
		}
	}
	return nil
}

// Called on the final CLIENT representation before its physical write. A done
// item reserves identity but only a successfully delivered terminal can commit.
func (d *openAIAgentRecoveryDelivery) observeTools(body []byte, nested bool) {
	view := parseRawJSONView(body)
	var outputRes, itemRes gjson.Result
	if nested {
		outputRes = view.Get("response.output")
		itemRes = view.Get("item")
	} else {
		outputRes = view.Get("output")
	}
	d.observeToolsValidated(view, outputRes, itemRes, nested, openAIAgentCompletedResponse(body, nested))
}

func (d *openAIAgentRecoveryDelivery) observeToolsValidated(root, outputRes, itemRes gjson.Result, nested, terminal bool) {
	r := d.request
	if !d.toolEnabled || r.keyID <= 0 {
		return
	}
	hasItemObj := nested && itemRes.IsObject()
	hasOutputArr := outputRes.IsArray()
	if terminal {
		if d.httpNative || d.httpDesktopID > 0 {
			response := root
			if nested {
				response = root.Get("response")
			}
			d.httpResponse = strings.Clone(response.Get("id").Str)
		}
		d.toolTerminal = true
		hasItems := hasItemObj
		if !hasItems && hasOutputArr {
			outputRes.ForEach(func(_, _ gjson.Result) bool {
				hasItems = true
				return false
			})
		}
		if hasItems {
			d.toolFinal = make(map[string]bool)
		}
	}
	if !hasOutputArr && !hasItemObj {
		return
	}
	var storeCtx context.Context
	var cancel context.CancelFunc
	var seen map[string]bool
	checkedEventType := false
	eventIsOutputItemDone := false
	visitItem := func(item gjson.Result) {
		kind := item.Get("type").String()
		if kind != "function_call" && kind != "custom_tool_call" {
			return
		}
		if d.tools == nil {
			d.tools = make(map[string]openAIToolObservation)
		}
		if seen == nil {
			seen = make(map[string]bool)
			storeCtx, cancel = context.WithTimeout(d.ctx, 3*time.Second)
		}
		id := item.Get("call_id")
		if id.Type != gjson.String || id.String() == "" {
			d.toolInvalid = true
			return
		}
		key := r.toolKey(id.String())
		// A streaming done event and the terminal response can both
		// describe the same call. Limit distinct IDs, not observations.
		old, exists := d.tools[key]
		if !exists && len(d.tools) >= 64 {
			d.toolInvalid = true
			return
		}
		if seen[key] {
			d.toolInvalid = true
		}
		seen[key] = true
		if terminal && d.toolFinal != nil {
			d.toolFinal[key] = true
		}
		if !exists {
			if d.service.toolProofReserve(storeCtx, key, d.pending, d.proofTTL()) != nil {
				d.toolInvalid = true
			}
		}
		if !terminal && nested && !checkedEventType {
			eventIsOutputItemDone = root.Get("type").String() == "response.output_item.done"
			checkedEventType = true
		}
		complete := terminal || eventIsOutputItemDone
		fingerprint, valid := openAIToolFingerprint(item)
		if complete && !valid {
			d.toolInvalid = true
		}
		if complete && old.complete && old.fingerprint != fingerprint {
			d.toolInvalid = true
		}
		if complete {
			old = openAIToolObservation{kind: kind, fingerprint: fingerprint, complete: valid}
		}
		d.tools[key] = old
	}
	if hasOutputArr {
		outputRes.ForEach(func(_, item gjson.Result) bool {
			visitItem(item)
			return true
		})
	}
	if hasItemObj {
		visitItem(itemRes)
	}
	if cancel != nil {
		cancel()
	}
}

func (d *openAIAgentRecoveryDelivery) finishTools(ctx context.Context, completed bool) {
	if len(d.tools) == 0 {
		return
	}
	anchors := make(map[string]openAIToolAnchor)
	for key, anchor := range d.toolAnchors {
		anchors[key] = anchor
	}
	for _, item := range d.request.outputs {
		key := d.request.itemKey(item)
		if !d.keys[key] {
			continue
		}
		anchor := openAIToolAnchor{Owner: encodeOpenAIAgentRecoveryBinding(d.binding)}
		anchor.EpochKey = d.request.shadowEpochKey(item)
		anchor.Epoch = "ready:" + d.pending
		anchors[hex.EncodeToString(key[:])] = anchor
	}
	// These receipts never authorize encrypted history. Only the WS reconnect
	// path can open a sealed batch, and must claim all original receipts.
	anchorless := len(anchors) == 0 && len(d.keys) == 0 && len(d.request.outputs) == 0 && d.request.shadowObservation == nil
	local := d.wsToolReceipts != nil && anchorless
	valid := completed && d.toolTerminal && !d.toolInvalid && d.toolAnchorsValid
	var receipt string
	if valid && (d.httpNative || d.httpDesktopID > 0) && anchorless {
		receipt = d.httpReceipt(ctx)
	}
	valid = valid && (local || receipt != "" || d.service.checkToolAnchors(ctx, anchors, nil) == nil)
	if d.request.shadowObservation != nil && d.service.checkOpenAIReadableShadowObservation(ctx, d.request.shadowObservation) != nil {
		valid = false
	}
	for key, call := range d.tools {
		var record string
		if receipt != "" {
			record = receipt
		} else if local {
			record = d.localToolReceipt(key)
			if key == d.wsBatchKey {
				record += "." + d.wsBatchSeal
				d.wsBatchSeal = ""
			}
		} else {
			proof := openAIToolProof{Version: 1, Call: call.fingerprint, Producer: encodeOpenAIAgentRecoveryBinding(d.binding), Delivery: openAIToolHash(d.pending), Anchors: anchors}
			// Bind a later delivery to the exact input already consumed by
			// this owner. Store only the existing digest and item count.
			if r := d.request; d.httpNative && r.protectsDispatch() && r.toolResult && r.inputDigest != ([32]byte{}) {
				proof.PriorInput = hex.EncodeToString(r.inputDigest[:])
				proof.PriorCount = r.dispatch.inputCount
			}
			if shadow := d.request.shadowObservation; shadow != nil {
				proof.ShadowPrincipal, proof.ShadowTask = shadow.principal, shadow.task
				proof.ShadowDigest, proof.ShadowEpoch = openAIToolHash(shadow.raw), shadow.epoch
			}
			raw, _ := json.Marshal(proof)
			record = string(raw)
		}
		ok := valid && call.complete && (d.toolFinal == nil || d.toolFinal[key]) && len(record) <= OpenAIToolProvenanceMaxBytes
		ttl := OpenAIReadableShadowTTL
		if proofTTL := d.proofTTL(); ok && !local && receipt == "" && d.request.shadowObservation == nil && proofTTL > ttl {
			ttl = proofTTL
		}
		d.service.toolProofFinish(ctx, key, d.pending, record, ok, ttl)
		if ok && d.wsToolReceipts != nil {
			d.wsToolReceipts[key] = record
		}
	}
}

func (s *OpenAIGatewayService) checkToolProof(ctx context.Context, proof openAIToolProof) error {
	return s.checkToolProofWithAnchors(ctx, proof, nil)
}

func (s *OpenAIGatewayService) checkToolProofWithAnchors(ctx context.Context, proof openAIToolProof, checked map[string]openAIToolAnchor) error {
	if proof.Version != 1 || proof.Call == "" || proof.Producer == "" || proof.Delivery == "" {
		return openAIAgentRecoveryError("owner_conflict")
	}
	if err := s.checkToolAnchors(ctx, proof.Anchors, checked); err != nil {
		return err
	}
	if proof.ShadowTask != "" {
		store, ok := s.cache.(OpenAIReadableShadowCache)
		epochs, hasEpoch := s.cache.(OpenAIAgentRecoveryEpochCache)
		if !ok || !hasEpoch {
			return openAIAgentRecoveryError("store_unavailable")
		}
		raw, err := store.GetOpenAIReadableShadow(ctx, proof.ShadowPrincipal, proof.ShadowTask)
		if err != nil {
			return openAIAgentRecoveryError("store_unavailable")
		}
		epoch, err := epochs.GetOpenAIAgentRecoveryEpoch(ctx, proof.ShadowPrincipal+":"+proof.ShadowTask)
		if err != nil {
			return openAIAgentRecoveryError("store_unavailable")
		}
		if openAIToolHash(raw) != proof.ShadowDigest || epoch != proof.ShadowEpoch {
			return openAIAgentRecoveryError("owner_conflict")
		}
	}
	return nil
}

type openAIToolBatchReader interface {
	GetOpenAIToolProvenanceBatch(context.Context, []string) (map[string]string, error)
}

func (s *OpenAIGatewayService) verifyOpenAIToolInputs(ctx context.Context, r *openAIAgentRecoveryRequest, body []byte) error {
	return s.verifyOpenAIToolHistory(ctx, r, body, false)
}

func (s *OpenAIGatewayService) verifyOpenAIToolHistory(ctx context.Context, r *openAIAgentRecoveryRequest, body []byte, reportMissing bool) error {
	r.toolProofStatus = openAIToolProofRejected
	// A reconnect may bring the original calls as well as the results.
	// Check prior submissions before projecting or verifying that history.
	if p := wsContinuity(ctx); p.turn && r.toolResult && p.matches(r) {
		if _, err := s.checkSubmittedToolResults(ctx, r, body, false); err != nil {
			return err
		}
	}
	if _, reason := inspectOpenAIWSCompletedTools(body); reason != "" {
		return openAIRecoveryDiagnosticError("owner_conflict", reason, r)
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	policy := wsContinuity(ctx)
	allowMissing := reportMissing || policy.history && policy.initial == r && r.delivery == nil && !r.omittedHistory &&
		r.owner == nil && !r.conflict && !r.mixedOwners && r.lookupErr == nil && r.shadowObservation == nil &&
		len(r.known) == 0 && !gjson.GetBytes(body, "previous_response_id").Exists() && openAIWSContinuityFrame(body)
	missing, conflict := false, false
	refuse := func(reason string) error {
		r.diagnostics.proofFailure = reason
		return openAIRecoveryDiagnosticError("owner_conflict", "tool_provenance_unknown", r)
	}
	available := make(map[string]bool)
	for _, key := range r.keys {
		available[hex.EncodeToString(key[:])] = true
	}
	for key := range r.shadowFences {
		available[key] = true
	}
	items := gjson.GetBytes(body, "input").Array()
	var batch map[string]string
	if reader, ok := s.cache.(openAIToolBatchReader); ok && (allowMissing || r.protectsDispatch()) {
		var keys []string
		for _, item := range items {
			if kind := item.Get("type").Str; kind == "function_call" || kind == "custom_tool_call" {
				keys = append(keys, r.toolKey(item.Get("call_id").Str))
			}
		}
		var err error
		batch, err = reader.GetOpenAIToolProvenanceBatch(ctx, keys)
		if err != nil {
			r.diagnostics.proofFailure = "store_unavailable"
			return openAIRecoveryDiagnosticError("store_unavailable", "tool_provenance_unavailable", r)
		}
	}
	// A long history repeats the same anchors for many calls. Share reads
	// only within this pass; the final send starts with a fresh map.
	checked := make(map[string]openAIToolAnchor)
	lastCall := -1
	for index, item := range items {
		kind := item.Get("type").String()
		if kind != "function_call" && kind != "custom_tool_call" {
			continue
		}
		lastCall = index
		fingerprint, ok := openAIToolFingerprint(item)
		if !ok || r.userID <= 0 {
			return refuse("invalid_call")
		}
		key := r.toolKey(item.Get("call_id").String())
		raw, found := batch[key]
		var err error
		if !found {
			raw, err = s.toolProofGet(ctx, key)
		}
		pending := false
		for err == nil && strings.HasPrefix(raw, "pending:") {
			pending = true
			timer := time.NewTimer(5 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return refuse("pending_timeout")
			case <-timer.C:
			}
			raw, err = s.toolProofGet(ctx, key)
			// Once a pending proof was observed, exhausting this wait is the
			// same ownership refusal whether the timer or GET sees the deadline.
			// An independent backend timeout/error remains a store failure.
			if ctx.Err() == context.DeadlineExceeded && errors.Is(err, context.DeadlineExceeded) {
				return refuse("pending_timeout")
			}
		}
		if err != nil {
			r.diagnostics.proofFailure = "store_unavailable"
			return openAIRecoveryDiagnosticError("store_unavailable", "tool_provenance_unavailable", r)
		}
		if raw == "" || raw == "failed" || raw == "conflict" {
			if raw != "" {
				if !reportMissing || pending {
					return refuse("delivery_conflict")
				}
				conflict = true
			} else if pending {
				return refuse("pending_lost")
			}
			if !allowMissing {
				return refuse("missing")
			}
			// Keep the actual marker for the final send check. No such
			// entry ever becomes evidence of a successful delivery.
			if r.toolProofs == nil {
				r.toolProofs = make(map[string]openAIToolProofSnapshot)
			}
			r.toolProofs[key] = openAIToolProofSnapshot{unverified: true, raw: raw}
			missing = true
			continue
		}
		if strings.HasPrefix(raw, "local:") {
			return refuse("socket_only")
		}
		var proof openAIToolProof
		if len(raw) > OpenAIToolProvenanceMaxBytes || json.Unmarshal([]byte(raw), &proof) != nil {
			return refuse("invalid_record")
		}
		if proof.Call != fingerprint {
			return refuse("fingerprint_mismatch")
		}
		for anchor := range proof.Anchors {
			if !available[anchor] {
				r.diagnostics.proofFailure = "task_changed"
				return openAIRecoveryDiagnosticError("owner_conflict", "tool_provenance_task_changed", r)
			}
		}
		if err := s.checkToolProofWithAnchors(ctx, proof, checked); err != nil {
			r.diagnostics.proofFailure = "anchor_changed"
			return withOpenAIRecoveryDiagnostics(err, r, "tool_provenance_changed")
		}
		if r.toolProofs == nil {
			r.toolProofs = make(map[string]openAIToolProofSnapshot)
		}
		r.toolProofs[key] = openAIToolProofSnapshot{raw: raw, proof: proof}
	}
	if conflict {
		if !r.hasDeliveredToolPrefix(items, lastCall) {
			return refuse("delivery_conflict")
		}
		r.dispatch.record("cooldown_conflict_in_prior_input")
	}
	if missing {
		r.toolProofStatus = openAIToolProofMissing
		return refuse("missing")
	}
	r.toolProofStatus = openAIToolProofVerified
	return nil
}

// Client ordering alone cannot distinguish a past conflict from a live
// parallel call. Require the last validated call to attest the entire earlier
// input, with all conflicting pairs closed before that delivery.
func (r *openAIAgentRecoveryRequest) hasDeliveredToolPrefix(items []gjson.Result, lastCall int) bool {
	if r.owner == nil || lastCall <= 0 {
		return false
	}
	proof := r.toolProofs[r.toolKey(items[lastCall].Get("call_id").Str)].proof
	n := proof.PriorCount
	if n <= 0 || n > lastCall || proof.PriorInput == "" || proof.Producer != encodeOpenAIAgentRecoveryBinding(*r.owner) {
		return false
	}
	prefix := []byte{'['}
	for i, item := range items[:n] {
		if i > 0 {
			prefix = append(prefix, ',')
		}
		prefix = append(prefix, item.Raw...)
	}
	digest := openAIAgentRecoveryInputDigestFromRaw(append(prefix, ']'))
	if digest == ([32]byte{}) || proof.PriorInput != hex.EncodeToString(digest[:]) {
		return false
	}
	open := make(map[string]bool)
	for i, item := range items {
		if i == n && len(open) != 0 {
			return false
		}
		switch item.Get("type").Str {
		case "function_call", "custom_tool_call":
			id := item.Get("call_id").Str
			if i >= n && r.toolProofs[r.toolKey(id)].unverified {
				return false
			}
			open[id] = true
		case "function_call_output", "custom_tool_call_output":
			id := item.Get("call_id").Str
			if !open[id] {
				return false
			}
			delete(open, id)
		}
	}
	return len(open) == 0
}

func (s *OpenAIGatewayService) recheckOpenAIToolProofs(ctx context.Context, r *openAIAgentRecoveryRequest) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var batch map[string]string
	if reader, ok := s.cache.(openAIToolBatchReader); ok && (r.historyRepair != nil || (r.protectsDispatch() && len(r.toolProofs) > 0)) {
		keys := make([]string, 0, len(r.toolProofs))
		for key := range r.toolProofs {
			keys = append(keys, key)
		}
		var err error
		batch, err = reader.GetOpenAIToolProvenanceBatch(ctx, keys)
		if err != nil {
			return openAIRecoveryDiagnosticError("store_unavailable", "tool_provenance_unavailable", r)
		}
	}
	checked := make(map[string]openAIToolAnchor)
	for key, snapshot := range r.toolProofs {
		raw, found := batch[key]
		var err error
		if !found {
			raw, err = s.toolProofGet(ctx, key)
		}
		if err != nil {
			return openAIRecoveryDiagnosticError("store_unavailable", "tool_provenance_unavailable", r)
		}
		if raw != snapshot.raw {
			return openAIRecoveryDiagnosticError("owner_conflict", "tool_provenance_changed", r)
		}
		if snapshot.unverified && (r.reportedDispatchTools() || (r.historyRepair != nil && raw == "")) {
			continue // The projected history remains unverified and inert.
		}
		if err := s.checkToolProofWithAnchors(ctx, snapshot.proof, checked); err != nil {
			return withOpenAIRecoveryDiagnostics(err, r, "tool_provenance_changed")
		}
	}
	return nil
}
