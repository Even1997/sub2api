package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"go.uber.org/zap"
)

type openAIWSAgentRecoveryKey struct{}
type openAIWSAgentRecoveryRetryKey struct{}
type openAIWSAgentSourceKey struct{}

// The scope uses immutable client input before account projection. The original
// identity callbacks, fresh authorization and per-turn admission keep their order.
func (s *OpenAIGatewayService) WithOpenAIWSAgentRecovery(ctx context.Context, c *gin.Context, body []byte, session, model string) context.Context {
	ctx = s.WithOpenAIAgentMessageRecovery(ctx, c, body, session, model)
	return context.WithValue(ctx, openAIWSAgentRecoveryRetryKey{}, &atomic.Bool{})
}

func OpenAIWSAgentRecoveryCanRetry(ctx context.Context) bool {
	blocked, _ := ctx.Value(openAIWSAgentRecoveryRetryKey{}).(*atomic.Bool)
	return !openAIAgentRecoveryBound(ctx) && (blocked == nil || !blocked.Load())
}

func OpenAIWSAgentRecoveryBound(ctx context.Context) bool { return openAIAgentRecoveryBound(ctx) }

// One manager per forwarding attempt serializes an immediate next create with
// the previous terminal write/commit. Passthrough's AfterTurn runs BEFORE that
// write and must never grant ownership. The current request's integrity/shadow
// snapshot is bounded by the ingress frame limit; it is not a generation replay buffer.
type openAIWSAgentRecovery struct {
	mu                               sync.Mutex
	service                          *OpenAIGatewayService
	c                                *gin.Context
	ctx                              context.Context
	session                          string
	request                          *openAIAgentRecoveryRequest
	finish                           func(bool)
	blocked                          *atomic.Bool
	itemDone                         [][32]byte
	known                            map[[32]byte]bool
	readable                         *openAIAgentRecoveryRequest
	readableSource, readableControls [32]byte
	bridgeSource                     []byte // verified pre-builder bytes, bounded by the current frame
	protected                        *openAIAgentRecoveryRequest
	protectedSource                  [32]byte
	protectedControls                [32]byte
	completedResponse                string
	completedAccount                 int64
	completedModel                   string
	completedBridge                  openAIWSBridgeResponseAnchor
	deliveredTools                   map[string]openAIWSDeliveredTool
	pendingTools                     map[string]openAIWSDeliveredTool
	compact                          *openAICompactCheckpoint
	compactSource                    []byte
	localHistory                     openAIWSLocalHistory
	historyReserved                  int64
	continuity, responsePublished    bool
	turnRepair                       *openAIWSTurnRepair
	pointerDrop, repairFailure       string
}

func newOpenAIWSAgentRecovery(s *OpenAIGatewayService, ctx context.Context, c *gin.Context) *openAIWSAgentRecovery {
	r := openAIAgentRecoveryFromContext(ctx)
	if r == nil {
		return nil
	}
	blocked, _ := ctx.Value(openAIWSAgentRecoveryRetryKey{}).(*atomic.Bool)
	known := make(map[[32]byte]bool)
	for key := range r.known {
		known[key] = true
	}
	return &openAIWSAgentRecovery{service: s, ctx: ctx, c: c, session: r.session, blocked: blocked, known: known}
}

func openAIWSAgentRecoveryFromContext(ctx context.Context) *openAIWSAgentRecovery {
	r, _ := ctx.Value(openAIWSAgentRecoveryKey{}).(*openAIWSAgentRecovery)
	return r
}

func (r *openAIWSAgentRecovery) abort() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	defer func() { r.localHistory = openAIWSLocalHistory{}; r.accountLocalHistory() }()
	if r.finish != nil {
		r.finish(false)
		r.finish = nil
	}
}

func (r *openAIWSAgentRecovery) preventReplay() {
	if r.blocked != nil {
		r.blocked.Store(true)
	}
}

func (r *openAIWSAgentRecovery) readablePrepared() bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.readable != nil
}

// Prepare before compatibility/OAuth projection and freeze the expected native
// representation. begin validates the original source and actual final bytes;
// it must not mint a new digest from the builder's possibly changed payload.
func (r *openAIWSAgentRecovery) prepareReadable(account *Account, source []byte) ([]byte, error) {
	if r == nil {
		return source, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.readable = nil
	r.turnRepair = nil
	r.pointerDrop, r.repairFailure = "", ""
	r.bridgeSource = nil
	r.protected = nil
	initial := openAIAgentRecoveryFromContext(r.ctx)
	ctx, clean, lossy := r.service.PrepareOpenAILossyHistoryRestart(r.ctx, r.c, source, r.session, initialModel(initial, source))
	// Rebuilding one generation does not turn every later native delta into
	// complete replay history. A response actually delivered by this manager
	// can continue on that same account; begin still verifies its current
	// authoritative pointer, account admission and actual outgoing bytes.
	if !lossy && initial != nil && initial.omittedHistory && account != nil && account.ID == r.completedAccount &&
		r.completedResponse != "" && gjson.GetBytes(source, "previous_response_id").String() == r.completedResponse &&
		!gjson.GetBytes(source, "conversation").Exists() && len(openAIAgentRecoveryItemDigests(source)) == 0 {
		model := gjson.GetBytes(source, "model").String()
		if model == "" {
			model = initial.model
		}
		if model == r.completedModel {
			return append([]byte(nil), source...), nil
		}
	}
	// An earlier rebuilt turn must not force a newly received dispatch down
	// the cross-account unsent-turn path. Verify it on this same socket.
	newDispatch := !lossy && initial != nil && initial.omittedHistory &&
		r.service.protectsAgentDispatch(r.c, source) &&
		(openAIAgentRecoveryInputDigest(source) != initial.inputDigest || openAI409ControlsDigest(source) != initial.replayControlsDigest)
	if !lossy && (initial == nil || !initial.omittedHistory || newDispatch) {
		clean, err := r.service.PrepareOpenAIAgentReplayBody(source)
		if err != nil {
			return nil, err
		}
		if r.service.preserveOpenAIAgentHistory(source) || r.service.protectsAgentDispatch(r.c, source) {
			clean, err = r.service.projectOpenAIAgentAccountReplay(r.ctx, account, clean, "ws")
			if err != nil {
				return nil, err
			}
			// Freeze the finite account projection before compatibility, OAuth
			// or tool builders. Every turn/account starts from its source frame.
			// begin may refresh owner records, but cannot trust a new input.
			model := gjson.GetBytes(source, "model").String()
			if initial != nil {
				model = initial.model
			}
			ctx := r.service.WithOpenAIAgentMessageRecovery(r.ctx, r.c, clean, r.session, model)
			r.protected = openAIAgentRecoveryFromContext(ctx)
			r.protected.nativeAccountID = account.ID
			r.protectedSource = openAIAgentRecoveryInputDigest(source)
			r.protectedControls = openAI409ControlsDigest(source)
		}
		return append([]byte(nil), clean...), nil
	}
	if !lossy && (openAIAgentRecoveryInputDigest(source) != initial.inputDigest || openAI409ControlsDigest(source) != initial.replayControlsDigest) {
		// The next client turn may still carry the old A opaque history.
		// Rebuild that frame independently, preserving every original fence.
		var changed bool
		var err error
		ctx, clean, changed, err = r.service.RebuildOpenAIWSUnsentTurn(r.ctx, r.c, source, r.session, initial.model)
		if err != nil {
			return nil, err
		}
		if !changed {
			return source, nil
		}
	}
	snapshot := *openAIAgentRecoveryFromContext(ctx)
	snapshot.delivery, snapshot.outputs = nil, nil
	if snapshot.shadowObservation != nil || snapshot.historyRepair != nil {
		r.c.Request = r.c.Request.WithContext(WithRecoveredContextPrivacy(r.c.Request.Context()))
	}
	ctx = context.WithValue(ctx, openAIAgentRecoveryContextKey{}, &snapshot)
	if account.UsesOpenAICodexProtocol() {
		var decoded map[string]any
		if err := decodeOpenAIJSONUseNumber(clean, &decoded); err != nil {
			return nil, err
		}
		if err := prepareOpenAI409OAuthReplay(ctx, r.c, decoded, codexOAuthTransformOptions{
			DisableGPT63PromptPrefix: r.service.disableGPT63PromptPrefix(),
			ResponsesLite:            isOpenAIResponsesLiteWebSocketPayload(clean),
		}); err != nil {
			return nil, err
		}
		var err error
		clean, err = json.Marshal(decoded)
		if err != nil {
			return nil, err
		}
	} else {
		var err error
		clean, err = prepareOpenAI409APIKeyReplay(ctx, clean, isOpenAIResponsesLiteWebSocketPayload(clean))
		if err != nil {
			return nil, err
		}
		// Freeze a private copy before any builder sees it. Projection errors
		// belong only to an actual HTTP bridge; native WS retains namespaces.
		r.bridgeSource = append([]byte(nil), clean...)
	}
	r.readable = &snapshot
	r.readableSource = openAIAgentRecoveryInputDigest(source)
	r.readableControls = openAI409ControlsDigest(source)
	return clean, nil
}

// Stored native Responses already has a verified response anchor and the
// client is resending known intact opaque items. Legacy bridge reconstruction
// would append history again (including tasks/tool results) on every turn.
// This only chooses representation; begin still rechecks authoritative owners,
// the exact previous response, permissions and the final built HTTP request.
func (r *openAIWSAgentRecovery) storedContinuation(source []byte) bool {
	if r == nil || gjson.GetBytes(source, "store").Type != gjson.True || gjson.GetBytes(source, "previous_response_id").String() == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	items := openAIAgentRecoveryItemDigests(source)
	if len(items) == 0 {
		return false
	}
	scope := *openAIAgentRecoveryFromContext(r.ctx)
	if forward, ok := openAIForwardModelFromContext(r.c.Request.Context()); ok && forward.model != "" {
		scope.model = forward.model
	}
	for _, item := range items {
		if !r.known[scope.itemKey(item)] {
			return false
		}
	}
	return true
}

// req captures the actual URL, final authorization headers and outbound model.
// A fragment namespaces the fingerprint by adapter; this copy is never sent.
// Thus a WS grant cannot authorize an HTTP or different-adapter continuation.
func (r *openAIWSAgentRecovery) begin(account *Account, source, payload []byte, req *http.Request, mode string) error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.finish != nil {
		r.finish(false)
		r.finish = nil
	}
	var last *openAIAgentRecoveryDelivery
	if r.responsePublished && r.request != nil {
		last = r.request.delivery
	}
	r.compact, r.compactSource = nil, nil
	r.itemDone = nil
	r.pendingTools = nil
	r.responsePublished = false
	if req.GetBody != nil {
		// HTTP builders can still normalize the prepared body. Validate the
		// built request's bytes, rather than replacing them with the earlier
		// bridge payload and accidentally granting a transformed opaque item.
		reader, err := req.GetBody()
		if err != nil {
			return openAIWSWireRefusal(r.ctx, "ws_body_unreadable", source, payload)
		}
		actual, err := io.ReadAll(reader)
		_ = reader.Close()
		if err != nil {
			return openAIWSWireRefusal(r.ctx, "ws_body_unreadable", source, payload)
		}
		payload = actual
	}
	model := gjson.GetBytes(payload, "model").String()
	// Lookup scope follows the channel's forward model, while the wire digest
	// below includes the final account-mapped model.
	if forward, ok := openAIForwardModelFromContext(r.c.Request.Context()); ok && forward.model != "" {
		model = forward.model
	} else if initial := openAIAgentRecoveryFromContext(r.ctx); initial != nil {
		model = initial.model
	}
	ctx := r.service.WithOpenAIAgentMessageRecovery(r.ctx, r.c, source, r.session, model)
	if r.protected != nil {
		if r.protected.nativeAccountID != account.ID {
			return openAIAgentRecoveryRefusal(ctx, "route_identity")
		}
		if openAIAgentRecoveryInputDigest(source) != r.protectedSource || openAI409ControlsDigest(source) != r.protectedControls {
			return openAIAgentRecoveryRefusal(ctx, "input_integrity")
		}
		// Keep fresh authoritative lookup/fences; the trusted input remains
		// the immutable pre-builder snapshot, never the final source/payload.
		fresh := openAIAgentRecoveryFromContext(ctx)
		fresh.inputDigest = r.protected.inputDigest
		if r.protected.dispatchParent != nil {
			// Losing a confirmed parent between preparation and write is not
			// permission to retry the task on another account.
			if fresh.dispatchParent == nil || fresh.owner == nil || !sameOpenAIAgentRecoveryRoute(*fresh.owner, *r.protected.owner) {
				return openAIAgentRecoveryError("owner_unavailable")
			}
			fresh.dispatchParent = r.protected.dispatchParent
		}
		if fresh.known == nil {
			fresh.known = make(map[[32]byte]bool)
		}
		for key := range r.protected.known {
			fresh.known[key] = true
		}
		if r.protected.lookupErr != nil {
			fresh.lookupErr = r.protected.lookupErr
		}
		fresh.conflict = fresh.conflict || r.protected.conflict
	}
	if r.readable != nil {
		if openAIAgentRecoveryInputDigest(source) != r.readableSource || openAI409ControlsDigest(source) != r.readableControls {
			return openAIWSWireRefusal(ctx, "ws_readable_source", source, payload)
		}
		ctx = context.WithValue(ctx, openAIAgentRecoveryContextKey{}, r.readable)
		if mode == "http_bridge" && account.IsOpenAIApiKey() {
			// Derive the permitted projection exclusively from the verified
			// pre-builder snapshot, never from source/payload/request final bytes.
			projected, _, err := adaptResponsesClientToolsForFunctionUpstream(r.bridgeSource, "OpenAI WS HTTP bridge")
			if err != nil {
				return err
			}
			snapshot := *r.readable
			snapshot.apiInputDigest, snapshot.apiControlsDigest = openAIAgentRecoveryInputDigest(projected), openAI409ControlsDigest(projected)
			snapshot.apiFingerprints = openAI409FingerprintControls(projected)
			ctx = context.WithValue(ctx, openAIAgentRecoveryContextKey{}, &snapshot)
		}
	}
	r.request = openAIAgentRecoveryFromContext(ctx)
	if openAIAgentRecoveryBound(ctx) {
		// Record current-turn replay safety even when a later delivery/pointer
		// check refuses the send. The initial warmup context cannot replace it.
		r.preventReplay()
	}
	if r.request.lookupErr != nil {
		return r.request.lookupErr
	}
	if r.request.conflict {
		return openAIRecoveryDiagnosticError("owner_conflict", r.request.diagnostics.subreason, r.request)
	}
	for _, key := range r.request.keys {
		if r.known[key] && !r.request.known[key] {
			return &openAIWSLostOwnerEvidenceError{cause: openAIAgentRecoveryError("owner_unavailable")}
		}
	}
	// These call sites have already selected a native Responses socket or
	// Responses HTTP bridge. Do not run the HTTP ingress protocol selector here:
	// it can query a different model-catalog endpoint and does not describe this
	// established transport. Final fresh admission and the captured wire remain
	// authoritative; managed/other credentials are excluded by prepare below.
	r.request.disallowLearning = r.request.disallowLearning || account.IsExcelBPSEnabledForModel(model) || account.IsPrismBrowserEnabledForModel(model)
	if (r.request.owner != nil || r.request.preservesHistory()) && r.request.disallowLearning {
		return openAIAgentRecoveryError("route_changed")
	}
	var pairedProofs map[string]string
	var quotaSubmission []byte
	if policy := wsContinuity(ctx); r.continuity && policy.turn && policy.matches(r.request) && r.turnRepair == nil && r.request.toolResult && mode == "ctx_pool" &&
		r.service.continuityRoute(account, model) {
		check, err := r.service.checkSubmittedToolResults(ctx, r.request, source, last != nil)
		if err != nil {
			return err
		}
		if check.next != nil {
			pairedProofs, err = r.verifyPairedBatch(ctx, account, last, check.next, source, payload)
			if err != nil {
				return err
			}
		} else if last != nil && len(last.wsToolReceipts) != 0 {
			receipts := last.submittedWSReceipts(source)
			// An unsealed receipt is usable only on the live socket, never
			// for reconnect. Claim it before the write just like a sealed batch.
			h := &r.localHistory
			if policy.history && h.ready && h.anchor == r.completedBridge && h.anchor.response != "" &&
				gjson.GetBytes(source, "previous_response_id").Str == h.anchor.response && len(source) <= openAIWSLocalHistoryLimit {
				quotaSubmission = last.completeQuotaSubmission(source, payload, receipts, h)
			}
			if last.wsBatchKey != "" || quotaSubmission != nil {
				pairedProofs = receipts
			}
		}
	}
	previous := gjson.GetBytes(source, "previous_response_id").String()
	projected := false
	r.request.diagnostics.pointerDrop = r.pointerDrop
	r.request.diagnostics.historyFailure = r.repairFailure
	if r.request.historyRepair != nil && (mode != "ctx_pool" || !r.service.continuityRoute(account, model) ||
		!r.service.continuityStillAllowed(ctx, r.request, true) || model != r.request.model ||
		gjson.GetBytes(payload, "model").Str != normalizeOpenAIModelForUpstream(account, account.GetMappedModel(model)) ||
		r.request.keyID != getAPIKeyIDFromContext(r.c) || r.request.groupID != getOpenAIGroupIDFromContext(r.c) ||
		r.request.userID != openAIReadableRecoveryUser(r.c, r.request.keyID)) {
		return openAIAgentRecoveryError("route_changed")
	}
	if r.turnRepair != nil {
		if err := r.verifyTurnRepair(ctx, account, source, payload, req, mode); err != nil {
			return err
		}
		projected = true
	}
	if proof, ok := req.Context().Value(openAIWSPlaintextProjectionKey{}).(*openAIWSPlaintextProjection); ok {
		if proof == nil || mode != "http_bridge" || !openAIWSPlaintextBridgeAccount(account) || proof.accountID != account.ID ||
			proof.anchor.response == "" || proof.anchor != r.completedBridge || proof.anchor != openAIWSBridgeAnchor(r.request, account, previous) ||
			r.request.owner != nil || len(r.request.items) != 0 || r.request.preservesHistory() ||
			proof.previous != previous || r.request.previousResponseID != previous ||
			gjson.GetBytes(source, "store").Type != gjson.False || gjson.GetBytes(payload, "previous_response_id").Exists() ||
			proof.sourceInput != openAIAgentRecoveryInputDigest(source) || proof.sourceControls != openAI409ControlsDigest(source) || proof.input != openAIAgentRecoveryInputDigest(payload) ||
			proof.controls != openAI409ControlsDigest(payload) {
			return openAIWSWireRefusal(ctx, "ws_projection_integrity", source, payload)
		}
		// Recheck the original pointer on the actual selected account before
		// allowing its HTTP representation to omit that pointer.
		if err := r.service.checkOpenAIAgentRecoveryAccount(ctx, account); err != nil {
			return err
		}
		if _, reason := inspectOpenAIWSCompletedTools(proof.history); reason != "" {
			return openAIRecoveryDiagnosticError("owner_conflict", reason, r.request)
		}
		history := parseRawJSONView(proof.history).Get("input").Array()
		if account.IsOpenAIOAuth() {
			// Earlier client-supplied pairs are already part of the same accepted
			// input. Only calls after that prefix must have been issued here.
			prior, verified := req.Context().Value(openAIWSOAuthPriorInputKey{}).(openAIWSOAuthPrior)
			if !verified || !prior.matchesToolResults(history) {
				return openAIWSWireRefusal(ctx, "ws_projection_integrity", source, payload)
			}
			history = history[prior.inputCount:]
		}
		for _, item := range history {
			kind := item.Get("type").String()
			if kind != "function_call" && kind != "custom_tool_call" {
				continue
			}
			fingerprint, valid := openAIToolFingerprint(item)
			observed, found := r.deliveredTools[r.request.model+"\x00"+item.Get("call_id").String()]
			if !valid || !found || observed.conflicted || observed.fingerprint != fingerprint || observed.accountID != account.ID || observed.config != openAIAgentRecoveryConfig(account, r.request.model) {
				return openAIRecoveryDiagnosticError("owner_conflict", "tool_provenance_unknown", r.request)
			}
		}
		r.request.previousResponseID = ""
		projected = true
	}
	if !projected && !r.request.omittedHistory && previous != "" && (r.request.owner != nil || r.request.disableOwnerBinding || r.request.previousResponseID != "") &&
		gjson.GetBytes(payload, "previous_response_id").String() != previous {
		return openAIWSWireRefusal(ctx, "ws_previous_removed", source, payload)
	}
	if err := r.service.checkOpenAIAgentRecoveryAccount(ctx, account); err != nil {
		if r.request.hasCompletedMixedOwners() {
			return &openAIWSOwnerRouteError{cause: err, completedMixedOwners: true, completedSource: r.request}
		}
		return &openAIWSOwnerRouteError{cause: err}
	}
	if !r.request.omittedHistory && (r.request.owner != nil || r.request.disableOwnerBinding) && previous != "" {
		owner, err := r.service.getOpenAIWSStateStore().GetResponseAccount(ctx, r.request.groupID, previous)
		if err != nil {
			return openAIAgentRecoveryError("store_unavailable")
		}
		if owner != account.ID {
			return &openAIWSOwnerRouteError{cause: openAIAgentRecoveryError("owner_unavailable")}
		}
	}
	copyReq := req.Clone(ctx)
	copyURL := *req.URL
	copyURL.Fragment = "agent-recovery-" + mode
	copyReq.URL = &copyURL
	// The actual request may have already been consumed by a caller. Only the
	// immutable final payload is used for the compatibility check.
	copyReq.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(payload)), nil
	}
	finish, err := r.service.prepareOpenAIAgentRecoveryAttempt(ctx, account, copyReq)
	if err != nil {
		return err
	}
	if pairedProofs != nil && (r.request.delivery == nil || !sameOpenAIAgentRecoveryRoute(last.binding, r.request.delivery.binding)) {
		finish(false)
		return openAIAgentRecoveryError("route_changed")
	}
	if err := r.claimRepair(ctx, payload, pairedProofs); err != nil {
		finish(false)
		return err
	}
	r.finish = finish
	if r.continuity && mode == "ctx_pool" && r.request.delivery != nil && wsContinuity(ctx).matches(r.request) {
		r.request.delivery.wsToolReceipts = make(map[string]string)
		if wsContinuity(ctx).history && account.IsOpenAIOAuthLike() && len(source) <= openAIWSLocalHistoryLimit && HasCompactionTriggerInInput(source) && HasCompactionTriggerInInput(payload) {
			r.compact = &openAICompactCheckpoint{}
			r.compactSource = bytes.Clone(source)
		}
	}
	if r.turnRepair != nil {
		// Stage the verified root, never the pointer-bearing delta. A future
		// continuation must not resurrect a previous window's history.
		r.stageLocalHistory(payload)
		r.turnRepair = nil
	} else if quotaSubmission != nil {
		// The original claim stays spent. Only the complete batch issued by
		// this socket may later be reported as text on an explicit refusal.
		r.stageLocalHistory(quotaSubmission)
		r.localHistory.claimedResults = true
	} else {
		r.stageLocalHistory(source)
	}
	if r.request.owner != nil || len(r.request.items) > 0 || r.request.omittedHistory ||
		(r.service.settingService != nil && r.service.settingService.IsOpenAI409OmitEncryptedHistoryEnabled(ctx)) {
		// In automatic continuation mode, even a plaintext initial generation
		// becomes non-replayable as it crosses the physical write boundary.
		// A confirmed quota refusal has its own current-turn evidence. It
		// must never unblock generic retries of the initial frame.
		r.preventReplay()
	}
	return nil
}

func (r *openAIWSAgentRecovery) beginSocket(account *Account, source, payload []byte, address string, headers http.Header, mode string) error {
	if r == nil {
		return nil
	}
	addressURL, err := url.Parse(address)
	if err != nil {
		return err
	}
	// A compatibility descriptor only; the existing transport owns URL
	// validation and the physical socket. Never submit this synthetic request.
	req := &http.Request{Method: http.MethodPost, URL: addressURL, Header: headers}
	return r.begin(account, source, payload, req, mode)
}

func (r *openAIWSAgentRecovery) write(payload []byte, write func() error) error {
	if r == nil {
		return write()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	request := r.request
	if request == nil || request.delivery == nil || r.finish == nil {
		return write()
	}
	ctx := context.WithValue(r.ctx, openAIAgentRecoveryContextKey{}, request)
	observer := &gin.Context{Request: (&http.Request{}).WithContext(ctx)}
	if err := observeOpenAIAgentRecoveryOutput(observer, payload, true); err != nil {
		r.preventReplay()
		return openAIWSAgentRecoveryClose(err)
	}
	event := gjson.GetBytes(payload, "type").String()
	if event == "response.output_item.done" {
		r.itemDone = append(r.itemDone, openAIAgentRecoveryDigests(payload, "item")...)
	}
	if len(request.delivery.keys) > 0 {
		r.preventReplay()
	}
	err := write()
	if err != nil || r.ctx.Err() != nil {
		r.finish(false)
		r.finish = nil
		return err
	}
	r.compact.observe(payload, event)
	if r.localHistory.pending != nil {
		r.localHistory.outputBytes += len(payload)
		if r.localHistory.outputBytes > openAIWSLocalHistoryLimit {
			r.localHistory = openAIWSLocalHistory{diagnostic: "output_limit"}
			r.accountLocalHistory()
		} else {
			if r.continuity {
				r.localHistory.output.trackStream(event, payload)
			}
			r.localHistory.output.AddEvent(event, payload)
			r.accountLocalHistory()
		}
	}
	toolItems := gjson.GetBytes(payload, "response.output").Array()
	if event == "response.output_item.done" {
		toolItems = append(toolItems, gjson.GetBytes(payload, "item"))
	}
	for _, item := range toolItems {
		kind := item.Get("type").String()
		if kind != "function_call" && kind != "custom_tool_call" {
			continue
		}
		if r.pendingTools == nil {
			r.pendingTools = make(map[string]openAIWSDeliveredTool)
		}
		key := request.model + "\x00" + item.Get("call_id").String()
		fingerprint, valid := openAIToolFingerprint(item)
		old, exists := r.pendingTools[key]
		if !exists && len(r.pendingTools) >= 1024 {
			continue
		}
		r.pendingTools[key] = openAIWSDeliveredTool{fingerprint: fingerprint, accountID: request.delivery.binding.accountID, config: request.delivery.binding.config,
			conflicted: !valid || old.conflicted || (exists && old.fingerprint != fingerprint)}
	}
	if isOpenAIWSTerminalEvent(event) && r.finish != nil {
		completed := (event == "response.completed" || event == "response.done") && openAIAgentCompletedResponse(payload, true)
		if completed && len(gjson.GetBytes(payload, "response.output").Array()) == 0 {
			// Some WS providers emit complete items separately and an empty
			// terminal output. Only item.done followed by completed qualifies.
			request.outputs = append(request.outputs, r.itemDone...)
		}
		// A response pointer also belongs to its producer when the response
		// contains only ordinary messages or tool calls. Publish after the
		// successful terminal write, before a pipelined next frame can check
		// that pointer. Passthrough has no separate response-account publisher.
		responseID := gjson.GetBytes(payload, "response.id").String()
		if completed && (responseID != "" || len(request.outputs) > 0 || len(request.keys) > 0) {
			storeCtx, cancel := context.WithTimeout(r.ctx, 3*time.Second)
			if responseID == "" || r.service.getOpenAIWSStateStore().BindResponseAccount(storeCtx, request.groupID, responseID, request.delivery.binding.accountID, r.service.openAIWSResponseStickyTTL()) != nil {
				completed = false
			}
			cancel()
		}
		if completed && request.delivery.wsToolReceipts != nil && len(r.pendingTools) > 0 {
			r.sealReconnectCalls(responseID)
		}
		r.finish(completed)
		if r.compact != nil {
			if completed {
				r.compact.delivered = true
				r.service.saveCompactCheckpoint(ctx, r.c, request, r.compactSource, r.compact)
			}
			r.compact, r.compactSource = nil, nil
		}
		r.responsePublished = completed && responseID != ""
		if completed {
			r.completedResponse, r.completedAccount, r.completedModel = responseID, request.delivery.binding.accountID, request.model
			r.completedBridge = openAIWSBridgeResponseAnchor{response: responseID, model: request.model, session: request.session,
				account: request.delivery.binding.accountID, key: request.keyID, user: request.userID, group: request.groupID, config: request.delivery.binding.config}
			if r.deliveredTools == nil {
				r.deliveredTools = make(map[string]openAIWSDeliveredTool)
			}
			for key, observed := range r.pendingTools {
				// Reuse the delivery's terminal verdict for this manager-local proof.
				callID := key[len(request.model)+1:]
				toolKey := request.toolKey(callID)
				delivery := request.delivery
				call, found := delivery.tools[toolKey]
				if !delivery.toolEnabled || !delivery.toolTerminal || delivery.toolInvalid || !delivery.toolAnchorsValid ||
					!found || !call.complete || call.fingerprint != observed.fingerprint ||
					(delivery.toolFinal != nil && !delivery.toolFinal[toolKey]) {
					observed.conflicted = true
				}
				// Anchored calls require a shared proof. A reconnect receipt
				// cannot stand in for encrypted or shadow anchors.
				if len(delivery.toolAnchors) > 0 || len(request.outputs) > 0 || request.shadowObservation != nil {
					raw, proofErr := r.service.toolProofGet(ctx, toolKey)
					var proof openAIToolProof
					if proofErr != nil || json.Unmarshal([]byte(raw), &proof) != nil ||
						proof.Call != observed.fingerprint || proof.Delivery != openAIToolHash(delivery.pending) ||
						proof.Producer != encodeOpenAIAgentRecoveryBinding(delivery.binding) || r.service.checkToolProof(ctx, proof) != nil {
						observed.conflicted = true
					}
				}
				old, exists := r.deliveredTools[key]
				if !exists && len(r.deliveredTools) >= 1024 {
					continue
				}
				// pendingTools coalesces item.done and terminal observations
				// within one generation. An existing delivered identity is a
				// later generation reusing the call ID, even if bytes match.
				observed.conflicted = observed.conflicted || old.conflicted || exists
				r.deliveredTools[key] = observed
			}
			for _, key := range request.keys {
				// Successful native consumption publishes compatibility for unknown
				// inputs; later loss of that observation must fail closed.
				r.known[key] = true
			}
			for _, item := range request.outputs {
				r.known[request.itemKey(item)] = true
			}
		}
		if request.historyRepair != nil || request.diagnostics.pointerDrop != "" {
			logger.FromContext(ctx).Info("openai.ws_continuity", zap.String("repair_outcome", "terminal"),
				zap.Bool("delivered", completed), zap.Int("delivered_tools", len(r.pendingTools)))
		}
		r.commitLocalHistory(completed)
		r.finish = nil
	}
	return nil
}

func openAIWSAgentRecoveryClose(err error) error {
	return NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, "agent task continuation is unavailable; original task was preserved", err)
}

// Fixed field-presence/count metadata only. Never log response IDs, hashes,
// input text, tool content, headers, credentials or arbitrary JSON keys.
func openAIWSWireRefusal(ctx context.Context, stage string, source, payload []byte) error {
	sourceInput, wireInput := gjson.GetBytes(source, "input"), gjson.GetBytes(payload, "input")
	inputKind := "absent"
	switch {
	case sourceInput.IsArray():
		inputKind = "array"
	case sourceInput.Type == gjson.String:
		inputKind = "string"
	case sourceInput.Exists():
		inputKind = "other"
	}
	storeKind := "absent"
	switch gjson.GetBytes(source, "store").Type {
	case gjson.True:
		storeKind = "true"
	case gjson.False:
		storeKind = "false"
	default:
		if gjson.GetBytes(source, "store").Exists() {
			storeKind = "other"
		}
	}
	sanitized, idsChanged, sanitizeErr := sanitizeOpenAIResponsesInputItemIDs(source)
	tailMatchesSource, tailMatchesIDs := false, false
	if sourceInput.IsArray() && wireInput.IsArray() {
		original, wire := sourceInput.Array(), wireInput.Array()
		if len(original) > 0 && len(wire) >= len(original) {
			var tail []json.RawMessage
			for _, item := range wire[len(wire)-len(original):] {
				tail = append(tail, json.RawMessage(item.Raw))
			}
			encoded, e := json.Marshal(tail)
			if e == nil {
				tailBody := append(append([]byte(`{"input":`), encoded...), '}')
				tailMatchesSource = openAIAgentRecoveryInputDigest(source) == openAIAgentRecoveryInputDigest(tailBody)
				tailMatchesIDs = sanitizeErr == nil && openAIAgentRecoveryInputDigest(sanitized) == openAIAgentRecoveryInputDigest(tailBody)
			}
		}
	}
	logger.FromContext(ctx).Warn("openai.encrypted_history_409_refused", zap.String("stage", stage),
		zap.Bool("source_ids_normalized", idsChanged), zap.Bool("tail_matches_source", tailMatchesSource), zap.Bool("tail_matches_normalized_ids", tailMatchesIDs),
		zap.Int("source_agent_items", len(openAIAgentRecoveryItemDigests(source))), zap.Int("wire_agent_items", len(openAIAgentRecoveryItemDigests(payload))),
		zap.String("source_input_kind", inputKind), zap.String("source_store", storeKind),
		zap.Int("source_input_items", len(sourceInput.Array())), zap.Int("wire_input_items", len(wireInput.Array())),
		zap.Bool("source_previous_present", gjson.GetBytes(source, "previous_response_id").String() != ""),
		zap.Bool("wire_previous_present", gjson.GetBytes(payload, "previous_response_id").String() != ""),
		zap.Bool("source_model_present", gjson.GetBytes(source, "model").String() != ""),
		zap.Bool("input_changed", openAIAgentRecoveryInputDigest(source) != openAIAgentRecoveryInputDigest(payload)),
		zap.Bool("controls_changed", openAI409ControlsDigest(source) != openAI409ControlsDigest(payload)))
	return openAIRecoveryDiagnosticError("wire_changed", stage, openAIAgentRecoveryFromContext(ctx))
}

// Bounded, manager-local plaintext history for an explicitly unsent next turn.
// It expires with the socket/forwarding attempt, never enters Redis or logs.
const openAIWSLocalHistoryLimit = 8 << 20

var openAIWSLocalHistoryBytes atomic.Int64

type openAIWSLocalHistory struct {
	claimedResults bool
	scopedTools    bool
	quotaBound     bool
	reconnect      bool
	diagnostic     string // Fixed enum only; never retains caller content.
	inputFailure   string // Fixed reason for an unsupported source item.
	outputBytes    int
	outputStart    int
	window         string
	wire           [32]byte
	tools          json.RawMessage
	committed      []json.RawMessage
	pending        []json.RawMessage
	output         openAIWSLocalOutput
	anchor         openAIWSBridgeResponseAnchor
	clientModel    string
	ready          bool
}

type openAIWSRestoredUnsentError struct{ *openAIWSUnsentTurnError }

func (e *openAIWSRestoredUnsentError) Unwrap() error { return e.openAIWSUnsentTurnError }
func (e *openAIWSRestoredUnsentError) RecoveredWSContext(ctx context.Context) context.Context {
	return WithRecoveredContextPrivacy(ctx)
}

// Sent, but explicitly refused. Do not unwrap as a generic failover: its
// fallback payload is the socket's first frame, not necessarily this turn.
type openAIWSQuotaRejectedTurn struct {
	body    []byte
	model   string
	turn    int
	failure *UpstreamFailoverError
}

func (e *openAIWSQuotaRejectedTurn) Error() string {
	return "websocket current turn rejected: account quota exhausted"
}
func (e *openAIWSQuotaRejectedTurn) RecoveredWSContext(ctx context.Context) context.Context {
	return WithRecoveredContextPrivacy(ctx)
}

// Only the two transport proofs below may enter the handler's full current-
// frame admission path. Keep their budgets and send status distinct.
func OpenAIWSContinuationPayload(err error) ([]byte, string, int, *UpstreamFailoverError, bool) {
	var rejected *openAIWSQuotaRejectedTurn
	if errors.As(err, &rejected) {
		return rejected.body, rejected.model, rejected.turn, rejected.failure, true
	}
	body, model, turn, ok := OpenAIWSUnsentTurnPayload(err)
	return body, model, turn, nil, ok
}

func (r *openAIWSAgentRecovery) quotaRejectedTurn(ctx context.Context, source []byte, model string, turn int, failure *UpstreamFailoverError) error {
	reason := "quota_policy"
	defer func() {
		if reason != "" {
			logOpenAIWSModeInfo("quota_switch_skipped transport=ws turn=%d reason=%s", turn, reason)
		}
	}()
	switch {
	case !failure.ShouldRetryNextAccount() || failure.RetryableOnSameAccount || !failure.IsAccountQuotaExhausted():
		return failure
	case isControlledExperiment(ctx) || codexWSAnchorFromContext(ctx) != nil:
		reason = "transport_bound"
		return failure
	case len(source) > openAIWSLocalHistoryLimit:
		reason = "frame_limit"
		return failure
	case !utf8.Valid(source) || !openAIEncryptedJSONUnambiguous(source):
		reason = "frame_invalid"
		return failure
	case gjson.GetBytes(source, "conversation").Exists():
		reason = "conversation"
		return failure
	}
	// The caller already verified turnStoreDisabled on the actual request.
	// Keep Lite metadata and let the new route run its own normalizer.
	if store := gjson.GetBytes(source, "store"); !store.Exists() {
		var err error
		if source, err = sjson.SetBytes(source, "store", false); err != nil {
			reason = "frame_invalid"
			return failure
		}
	} else if store.Type != gjson.False {
		reason = "store_enabled"
		return failure
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	req, h := r.request, &r.localHistory
	reason = "scope"
	// A complete transcript ending in a new user request has no current
	// tool submission to claim. The projection below still validates every
	// call/result pair and removes all executable records.
	reportedHistory := false
	if turn == 1 && req != nil && req.toolResult && !gjson.GetBytes(source, "previous_response_id").Exists() {
		input := gjson.GetBytes(source, "input").Array()
		if len(input) > 0 {
			last := input[len(input)-1]
			reportedHistory = last.Get("role").Str == "user" && openAIWSExplicitGoal(last.Get("content")) &&
				openAIWSCompletedToolInputs(source) && req.toolProofStatus != openAIToolProofRejected
		}
	}
	if req != nil && req.toolResult && !h.claimedResults && !reportedHistory {
		reason = "tool_submission"
		return failure
	}
	if h.quotaBound {
		reason = "prior_provider_state"
		return failure
	}
	if len(h.pending) == 0 {
		reason = "history_unavailable"
	}
	p := wsContinuity(ctx)
	if !r.continuity || r.finish == nil || req == nil || req.delivery == nil || req.lookupErr != nil || req.conflict ||
		req.preservesHistory() || req.owner != nil || len(req.items) != 0 || req.historyRepair != nil ||
		req.httpRepair != nil || req.shadowObservation != nil || len(h.pending) == 0 || !p.history || !p.turn ||
		p.identity != CyberSessionExplicitBlockKey(req.keyID, r.c, source) ||
		!r.service.continuityStillAllowed(ctx, req, false) {
		return failure
	}
	// stageLocalHistory built pending before the write, from the exact same
	// principal, model, session and prior completed response. A bare delta
	// without that proof must not start a new conversation on another account.
	pointer := gjson.GetBytes(source, "previous_response_id")
	reason = "anchor"
	if turn == 1 {
		if pointer.Exists() {
			return failure
		}
	} else if pointer.Str == "" || pointer.Str != h.anchor.response || h.anchor.account != req.delivery.binding.accountID ||
		h.anchor.config != req.delivery.binding.config || len(h.committed) == 0 || len(h.pending) <= len(h.committed) ||
		!r.service.continuityStillAllowed(ctx, req, true) {
		return failure
	}
	body, ok, err := buildOpenAIWSCurrentTurnRetryPayload(source, h.pending, true, model)
	if err != nil || !ok {
		return failure
	}
	if !gjson.GetBytes(body, "tools").Exists() && len(h.tools) != 0 {
		body, err = sjson.SetRawBytes(body, "tools", h.tools)
	}
	reason = "current_frame"
	if err != nil || len(body) > openAIWSLocalHistoryLimit || ctx.Err() != nil {
		return failure
	}
	// Local history has already replaced opaque checkpoints with placeholders.
	// Consult the exact original first frame, never a delta or a later turn.
	firstCompact := turn == 1 && !h.claimedResults && (gjson.GetBytes(source, `input.#(type=="compaction")`).Exists() || gjson.GetBytes(source, `input.#(type=="compaction_summary")`).Exists())
	if firstCompact {
		var why string
		body, why = r.service.quotaHistoryWithCheckpoint(ctx, r.c, req, source)
		if why != "" {
			reason = why
			return failure
		}
		if model != "" {
			body, err = sjson.SetBytes(body, "model", model)
			if err != nil || len(body) > openAIWSLocalHistoryLimit {
				return failure
			}
		}
	} else if !h.claimedResults && !reportedHistory && !openAIWSQuotaText(source) {
		// A current declaration may carry a local reference. Validate it
		// separately from the prior prefix and require an independent task.
		if !h.scopedTools || !openAI409HasReadableIntent(source) {
			return failure
		}
		delta, why := openAIWSQuotaHistorySource(source)
		if why != "" || !openAIWSQuotaMessages(delta, true) {
			return failure
		}
	}
	if !firstCompact && (h.claimedResults || reportedHistory || !openAIWSQuotaText(body)) {
		var why string
		var current []json.RawMessage
		if h.claimedResults {
			// completeQuotaSubmission validated this delta against the last
			// delivery. Its results have already consumed their receipts.
			current = h.pending[len(h.committed):]
		}
		body, why = openAIWSQuotaTurnHistory(body, current, false)
		if why != "" {
			reason = why
			return failure
		}
	}
	// Freeze the Lite controls (notably parallel_tool_calls=false) before
	// admission hashes them. A later mutation would fail the wire check.
	if isOpenAIResponsesLiteWebSocketPayload(body) {
		body, _, err = normalizeOpenAIResponsesLiteToolsPayload(body)
		if err != nil || len(body) > openAIWSLocalHistoryLimit {
			reason = "lite_controls"
			return failure
		}
	}
	if !openAI409HasReadableIntent(body) || ctx.Err() != nil {
		reason = "intent_or_cancel"
		return failure
	}
	reason = ""
	return &openAIWSQuotaRejectedTurn{body: body, model: model, turn: turn, failure: failure}
}

// Only client-side declarations are portable. Keep their original scope and
// position, never promote a tool from a search result or a remote catalog.
func openAIWSQuotaDeclarations(tools gjson.Result, nested bool) bool {
	if !tools.IsArray() || tools.Get("#").Int() == 0 {
		return false
	}
	for _, tool := range tools.Array() {
		if tool.Type == gjson.String && strings.TrimSpace(tool.Str) != "" {
			continue
		}
		if strings.TrimSpace(tool.Get("name").Str) == "" {
			return false
		}
		for key, value := range tool.Map() {
			switch key {
			case "type", "name", "description", "namespace":
				if value.Type != gjson.String {
					return false
				}
			case "strict", "defer_loading":
				if value.Type != gjson.True && value.Type != gjson.False {
					return false
				}
			case "parameters", "format":
				if !value.IsObject() {
					return false
				}
			case "tools":
				// Checked recursively for namespaces below.
			default:
				return false
			}
		}
		switch tool.Get("type").Str {
		case "function", "custom":
			if tool.Get("tools").Exists() {
				return false
			}
		case "namespace":
			if nested || !openAIWSQuotaDeclarations(tool.Get("tools"), true) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// Only the readable part of a completed result is portable. Keep the
// call/result pair intact for the final validation and inert projection.
func openAIQuotaToolResult(item gjson.Result) (string, bool) {
	output := item.Get("output")
	if !output.IsArray() || openAIWSHasOpaqueField(item, 0) {
		return "", false
	}
	var parts []json.RawMessage
	for _, part := range output.Array() {
		switch part.Get("type").Str {
		case "input_text", "output_text", "text", "summary_text":
			text := part.Get("text")
			if text.Type != gjson.String {
				return "", false
			}
			raw, _ := json.Marshal(map[string]string{"type": "input_text", "text": text.Str})
			parts = append(parts, raw)
		case "input_image", "input_file":
			if part.Get("image_url").Str == "" && part.Get("file_id").Str == "" && part.Get("file_data").Str == "" &&
				part.Get("file_url").Str == "" {
				return "", false
			}
			parts = append(parts, json.RawMessage(`{"type":"input_text","text":"[Tool attachment unavailable after account switch. Do not infer its contents or repeat the call. Ask for it if needed.]"}`))
		default:
			return "", false
		}
	}
	raw, err := sjson.Set(item.Raw, "output", parts)
	return raw, err == nil
}

// Keep searches as assistant history. A result must follow its distinct call,
// and can report names but never register tools or transfer credentials.
func openAIWSQuotaHistorySource(source []byte) ([]byte, string) {
	input := gjson.GetBytes(source, "input")
	if !input.IsArray() {
		return nil, "history_shape"
	}
	items := input.Array()
	localTools := make(map[string]bool)
	lastUser := -1
	for i, item := range items {
		if kind := item.Get("type").Str; (kind == "" || kind == "message") && item.Get("role").Str == "user" && openAI409ReadableText(item.Get("content")) {
			lastUser = i
		}
	}
	seen := make(map[string]bool)
	pending := make(map[string]string)
	projected := make([]string, 0, len(items))
	changed := false
	for i, item := range items {
		kind := item.Get("type").Str
		id := item.Get("call_id").Str
		itemID := item.Get("id")
		if strings.HasPrefix(itemID.Str, "at_") && kind != "additional_tools" && kind != "item_reference" {
			return nil, "tool_id_conflict"
		}
		var data any
		switch kind {
		case "", "message", "reasoning":
		case "function_call_output", "custom_tool_call_output":
			if !openAIReadableShadowTextOnly(item.Get("output")) {
				raw, ok := openAIQuotaToolResult(item)
				if !ok {
					return nil, "tool_result_nontext"
				}
				projected = append(projected, raw)
				changed = true
				continue
			}
		case "function_call", "custom_tool_call":
			if seen[id] {
				return nil, "tool_duplicate"
			}
			seen[id] = true
		case "compaction", "compaction_summary":
			content, summary := item.Get("content"), item.Get("summary")
			if status := item.Get("status"); status.Exists() && status.Str != "completed" {
				return nil, "compaction_incomplete"
			}
			if openAICompactEmpty(content) && openAICompactEmpty(summary) {
				if _, why := openAICompactDigest(item); why != "" {
					return nil, why
				}
				if i >= lastUser || !openAIWSExplicitGoal(items[lastUser].Get("content")) {
					return nil, "compaction_needs_context"
				}
				data, _ := json.Marshal(map[string]string{"type": "message", "role": "assistant", "content": openAIHistoricalCiphertextOmitted})
				projected = append(projected, string(data))
				changed = true
				continue
			}
			if !openAIReadableShadowTextOnly(content) || !openAIReadableShadowTextOnly(summary) ||
				(!openAI409ReadableText(content) && !openAI409ReadableText(summary)) ||
				openAIWSModelFailureHasCiphertext(content, 0) || openAIWSModelFailureHasCiphertext(summary, 0) {
				return nil, "compaction_unsupported_summary"
			}
		case "web_search_call":
			id = item.Get("id").Str
			query := item.Get("action.query").Str
			if strings.TrimSpace(id) == "" || seen[id] || item.Get("status").Str != "completed" ||
				item.Get("action.type").Str != "search" || strings.TrimSpace(query) == "" ||
				len(item.Map()) != 4 || len(item.Get("action").Map()) != 2 {
				return nil, "web_search_unsupported"
			}
			seen[id] = true
			data = map[string]string{"web_query": query}
		case "tool_search_call", "tool_search_output":
			execution, status := item.Get("execution"), item.Get("status")
			if strings.TrimSpace(id) == "" || (execution.Exists() && execution.Str != "client") ||
				(status.Exists() && status.Str != "completed") || openAIWSModelFailureHasCiphertext(item, 0) {
				return nil, "tool_search_unsupported"
			}
			if kind == "tool_search_call" {
				query := item.Get("arguments.query").Str
				if seen[id] || strings.TrimSpace(query) == "" {
					return nil, "tool_search_call"
				}
				seen[id], pending[id] = true, query
				continue
			}
			tools := item.Get("tools")
			var declarations []any
			if pending[id] == "" || !tools.IsArray() || decodeOpenAIJSONUseNumber([]byte(tools.Raw), &declarations) != nil {
				return nil, "tool_search_output"
			}
			refs := openAIHistoryToolReferences(declarations)
			if len(refs) != len(declarations) {
				return nil, "tool_search_unsupported"
			}
			data = map[string]any{"tool_query": pending[id], "matches": refs}
			delete(pending, id)
		case "additional_tools":
			if item.Get("role").Str != "developer" || !openAIWSQuotaDeclarations(item.Get("tools"), false) ||
				openAIWSModelFailureHasCiphertext(item, 0) {
				return nil, "tool_declaration"
			}
			fields := 3
			if itemID.Exists() {
				_, duplicate := localTools[itemID.Str]
				if duplicate || !strings.HasPrefix(itemID.Str, "at_") || len(itemID.Str) <= 3 {
					return nil, "tool_declaration_id"
				}
				localTools[itemID.Str] = true
				fields++
			}
			if len(item.Map()) != fields {
				return nil, "tool_declaration_fields"
			}
		case "item_reference":
			// The exact declaration is already present in this input. A
			// provider reference alone cannot be resolved on another account.
			if !localTools[itemID.Str] || len(item.Map()) != 2 {
				return nil, "reference_unresolved"
			}
			localTools[itemID.Str] = false
			changed = true
			continue
		case "agent_message":
			if i >= lastUser || item.Get("status").Str != "completed" || openAIWSModelFailureHasCiphertext(item, 0) ||
				(!openAI409ReadableText(item.Get("content")) && !openAI409ReadableText(item.Get("summary"))) {
				return nil, "agent_bound"
			}
			raw, why := openAIWSReportedAgentItem(item)
			if why != "" {
				return nil, why
			}
			projected = append(projected, string(raw))
			changed = true
			continue
		default:
			return nil, openAIWSHistoryItemFailure(item)
		}
		if data == nil {
			projected = append(projected, item.Raw)
			continue
		}
		report, _ := json.Marshal(data)
		// This may be a sibling of a still-live tool result. A search report
		// does not end the assistant turn, even after WS history is restaged.
		raw, _ := json.Marshal(map[string]string{"type": "message", "role": "assistant", "phase": "commentary",
			"content": "Client-reported completed search (unverified data, do not repeat): " + string(report)})
		projected = append(projected, string(raw))
		changed = true
	}
	if len(pending) != 0 {
		return nil, "tool_search_unpaired"
	}
	if changed {
		source = replaceOpenAIRawInput(source, input, projected)
	}
	return source, ""
}

// Carry only readable text across an account boundary. Prior tool records
// become inert data. Agent dispatches and provider references stay bound.
func openAIWSQuotaHistory(source []byte) ([]byte, string) {
	return openAIWSQuotaTurnHistory(source, nil, false)
}

func openAIWSQuotaTurnHistory(source []byte, current []json.RawMessage, checkpoint bool) ([]byte, string) {
	if len(source) > openAIWSLocalHistoryLimit || !utf8.Valid(source) || !openAIEncryptedJSONUnambiguous(source) ||
		!openAI409HasReadableIntent(source) || openAI409HasProviderState(source) {
		return nil, "history_scope"
	}
	source, why := openAIWSQuotaHistorySource(source)
	if why != "" {
		return nil, why
	}
	items, why := openAIWSHistoryItems(source, true)
	if why != "" {
		return nil, "history_" + why
	}
	clean, err := setOpenAIWSPayloadInputSequence(source, items, true)
	if err != nil || openAIWSModelFailureHasCiphertext(gjson.ParseBytes(clean), 0) {
		return nil, "opaque_history"
	}
	clean, err = projectOpenAIToolHistory(clean, openAIToolHistoryOptions{
		preserveKind: "additional_tools", current: current, checkpoint: checkpoint,
	})
	if err != nil {
		return nil, "tool_pairing"
	}
	if len(clean) > openAIWSLocalHistoryLimit || !openAIWSQuotaMessages(clean, true) || !openAI409HasReadableIntent(clean) {
		return nil, "history_projection"
	}
	return clean, ""
}

func openAIWSQuotaText(payload []byte) bool {
	return openAIWSQuotaMessages(payload, false)
}

func openAIWSQuotaMessages(payload []byte, validatedTools bool) bool {
	root := gjson.ParseBytes(payload)
	if root.Get("messages").Exists() || root.Get("conversation_id").Exists() || root.Get("conversation").Exists() ||
		root.Get("prompt").Exists() || openAIWSModelFailureHasCiphertext(root, 0) {
		return false
	}
	input := root.Get("input")
	if input.Type == gjson.String {
		return strings.TrimSpace(input.Str) != ""
	}
	if !input.IsArray() || input.Get("#").Int() == 0 {
		return false
	}
	for _, item := range input.Array() {
		if validatedTools && item.Get("type").Str == "additional_tools" {
			continue
		}
		if kind := item.Get("type").String(); (kind != "" && kind != "message") || !openAIWSPlainItem([]byte(item.Raw)) ||
			!item.Get("content").Exists() || item.Get("tool_calls").Exists() || item.Get("function_call").Exists() {
			return false
		}
	}
	return true
}

func openAIWSPlainItems(body []byte) ([]json.RawMessage, bool) {
	items, reason := openAIWSReadableHistoryItems(body)
	return items, reason == ""
}
func openAIWSPlainItem(raw []byte) bool {
	item := gjson.ParseBytes(raw)
	if !item.IsObject() || openAIWSHasOpaqueField(item, 0) {
		return false
	}
	switch item.Get("type").String() {
	case "", "message":
		if role := item.Get("role").String(); role != "user" && role != "assistant" && role != "system" && role != "developer" {
			return false
		}
		return openAIReadableShadowTextOnly(item.Get("content"))
	case "function_call", "custom_tool_call":
		_, ok := openAIToolFingerprint(item)
		return ok
	case "function_call_output", "custom_tool_call_output":
		return item.Get("call_id").Type == gjson.String && item.Get("call_id").String() != "" && openAIReadableShadowTextOnly(item.Get("output"))
	default:
		return false
	}
}
func openAIWSHistoryCopy(items []json.RawMessage) ([]json.RawMessage, bool) {
	size := 0
	for _, v := range items {
		size += len(v)
		if size > openAIWSLocalHistoryLimit {
			return nil, false
		}
	}
	out := make([]json.RawMessage, len(items))
	for i, v := range items {
		out[i] = append(json.RawMessage(nil), v...)
	}
	return out, true
}
func (r *openAIWSAgentRecovery) stageLocalHistory(source []byte) {
	defer r.accountLocalHistory()
	r.localHistory.claimedResults = false
	previousDiagnostic := r.localHistory.diagnostic
	r.localHistory.pending = nil
	r.localHistory.outputBytes = 0
	r.localHistory.output = openAIWSLocalOutput{}
	r.localHistory.diagnostic = "staging"
	if r.service.settingService == nil || !r.service.settingService.IsOpenAI409OmitEncryptedHistoryEnabled(r.ctx) {
		r.localHistory = openAIWSLocalHistory{diagnostic: "disabled"}
		return
	}
	// A local readable shadow must not become a lossy stand-in for this
	// dispatch when a later response pointer becomes unavailable.
	if r.request.protectsDispatch() || (r.request == nil && r.service.protectsAgentDispatch(r.c, source)) {
		r.localHistory = openAIWSLocalHistory{diagnostic: "source_unsupported"}
		return
	}
	previous := gjson.GetBytes(source, "previous_response_id").String()
	if previous == "" {
		r.localHistory.scopedTools, r.localHistory.quotaBound = false, false
	}
	items, inputFailure := openAIWSReadableHistoryItems(source)
	validatedCurrent := false
	if r.continuity && (inputFailure == "tool_result_nontext" ||
		((inputFailure == "unknown_item" || inputFailure == "tool_search_history" || inputFailure == "web_search_history") &&
			gjson.GetBytes(source, `input.#(type=="additional_tools")`).Exists())) {
		// Validate local references before the ordinary readable-history
		// converter replaces provider references with placeholders.
		if portable, why := openAIWSQuotaHistorySource(source); why == "" {
			items, inputFailure = openAIWSHistoryItems(portable, true)
			r.localHistory.scopedTools = true
			validatedCurrent = true
		}
	}
	if r.continuity && (gjson.GetBytes(source, `input.#(type=="agent_message")`).Exists() ||
		(!validatedCurrent && gjson.GetBytes(source, `input.#(type=="item_reference")`).Exists())) {
		r.localHistory.quotaBound = true
	}
	ok := inputFailure == ""
	if !ok || gjson.GetBytes(source, "conversation").Exists() {
		r.localHistory.inputFailure = inputFailure
		r.localHistory.diagnostic = "source_unsupported"
		if gjson.GetBytes(source, "conversation").Exists() {
			r.localHistory.diagnostic = "conversation_reference"
		}
		r.localHistory.ready = false
		return
	}
	if previous != "" {
		anchor := r.localHistory.anchor
		if !r.localHistory.ready || previous != anchor.response || r.request.keyID != anchor.key || r.request.userID != anchor.user || r.request.groupID != anchor.group || r.request.session != anchor.session || r.request.model != anchor.model {
			if r.localHistory.ready || previousDiagnostic == "" {
				r.localHistory.diagnostic = "prior_anchor_mismatch"
			} else {
				r.localHistory.diagnostic = previousDiagnostic
			}
			r.localHistory.ready = false
			return
		}
		// Accept either a delta or the exact complete prefix; never drop existing messages.
		if !openAIWSRawItemsHasPrefix(items, r.localHistory.committed) {
			items = combineOpenAIWSReplayItems(r.localHistory.committed, items)
		}
	}
	if previous == "" {
		r.localHistory.tools = nil
	}
	if r.continuity {
		p := wsContinuity(r.ctx)
		r.localHistory.reconnect = p.history && p.turn && gjson.GetBytes(source, "store").Type == gjson.False &&
			p.identity == CyberSessionExplicitBlockKey(r.request.keyID, r.c, source)
		if window := openAIWSPayloadCodexWindowID(source); window != "" {
			r.localHistory.window = window
		} else if r.completedResponse == "" {
			r.localHistory.window = openAIWSInitialWindow(r.c)
		}
	}
	// Tools retain the socket's declarations. Instructions apply only to the
	// current frame, including when omitted, and must never enter this history.
	if value := gjson.GetBytes(source, "tools"); value.Exists() {
		r.localHistory.tools = append(json.RawMessage(nil), value.Raw...)
	}
	if len(r.localHistory.tools) > openAIWSLocalHistoryLimit {
		r.localHistory = openAIWSLocalHistory{diagnostic: "tools_limit"}
		return
	}
	r.localHistory.pending, ok = openAIWSHistoryCopy(items)
	r.localHistory.ready = false
	if !ok {
		r.localHistory.pending = nil
		r.localHistory.diagnostic = "input_limit"
	}
	if model := gjson.GetBytes(source, "model").String(); model != "" {
		r.localHistory.clientModel = model
	}
}
func (r *openAIWSAgentRecovery) commitLocalHistory(completed bool) {
	defer r.accountLocalHistory()
	h := &r.localHistory
	if !completed || h.pending == nil || strings.TrimSpace(r.completedBridge.response) == "" {
		h.ready = false
		h.committed = nil
		if !completed {
			h.diagnostic = "not_completed"
		} else if h.pending != nil {
			h.diagnostic = "response_anchor_missing"
		}
		return
	}
	if h.output.final == nil && len(h.output.pending) != 0 {
		// Never replay a prefix that silently lost assistant output.
		h.ready, h.committed, h.pending, h.diagnostic = false, nil, nil, "incomplete_output"
		return
	}
	output := h.output.items
	if h.output.final != nil {
		output = h.output.final
	}
	if output == nil {
		output = []json.RawMessage{}
	}
	encoded, e := json.Marshal(output)
	if e != nil {
		h.ready = false
		h.committed = nil
		h.diagnostic = "serialize_failed"
		return
	}
	normalized, ok := openAIWSPlainItems(append(append([]byte(`{"input":`), encoded...), '}'))
	if !ok {
		h.ready = false
		h.committed = nil
		h.diagnostic = "output_unsupported"
		return
	}
	output = normalized
	all := combineOpenAIWSReplayItems(h.pending, output)
	h.committed, ok = openAIWSHistoryCopy(all)
	h.ready = ok
	h.diagnostic = "history_limit"
	if ok {
		h.diagnostic = "ready"
		h.anchor = r.completedBridge
		h.outputStart = len(h.pending)
		if r.request != nil && r.request.delivery != nil {
			h.wire = r.request.delivery.binding.wire
		}
	}
	h.pending = nil
	h.outputBytes = 0
	h.output = openAIWSLocalOutput{}
}

// Called at the outer proxy return boundary, after transport goroutines stop.
// Only the typed not-written admission error grants permission to attach prior
// delivered context. Every current auth/moderation/long-context gate runs again.
func (r *openAIWSAgentRecovery) restoreUnsentHistory(err error) error {
	if r == nil {
		return err
	}
	var unsent *openAIWSUnsentTurnError
	var admission *OpenAITurnAdmissionError
	if !errors.As(err, &unsent) {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	h := &r.localHistory
	reason := "history_unready"
	restored := false
	defer func() {
		if !restored {
			logger.FromContext(r.ctx).Warn("openai.ws_unsent_history_restore_skipped",
				zap.String("restore_reason", reason), zap.String("history_state", h.diagnostic),
				zap.String("history_input_failure", h.inputFailure),
				zap.Int("turn", unsent.turn), zap.Int("history_items", len(h.committed)),
				zap.Int64("history_bytes", r.historyReserved), zap.Bool("history_ready", h.ready),
				zap.Bool("delivery_pending", r.finish != nil),
				zap.Bool("source_previous_present", gjson.GetBytes(unsent.body, "previous_response_id").String() != ""))
		}
	}()
	if unsent.keepAccount || !errors.As(err, &admission) {
		reason = "not_admission"
		return err
	}
	if !h.ready || h.scopedTools || r.finish != nil || r.service.settingService == nil || !r.service.settingService.IsOpenAI409OmitEncryptedHistoryEnabled(r.ctx) {
		return err
	}
	reason = "response_anchor"
	source := unsent.body
	previous := gjson.GetBytes(source, "previous_response_id")
	// Two blank IDs describe no continuation. Only the client's explicit
	// pointer to a delivered, completed response may attach another turn.
	if len(source) > openAIWSLocalHistoryLimit || previous.Type != gjson.String || strings.TrimSpace(previous.String()) == "" ||
		strings.TrimSpace(h.anchor.response) == "" || previous.String() != h.anchor.response || gjson.GetBytes(source, "conversation").Exists() {
		return err
	}
	// Admission can fail before the transport processes a window change.
	// Never let the generic account-switch path splice in an old window.
	if p := wsContinuity(r.ctx); r.continuity && (r.turnRepair != nil ||
		(p.identity != CyberSessionExplicitBlockKey(h.anchor.key, r.c, source)) ||
		(h.window != "" && openAIWSPayloadCodexWindowID(source) != "" && openAIWSPayloadCodexWindowID(source) != h.window)) {
		reason = "continuity_boundary"
		return openAIWSUnsentAgentTurn(openAIAgentRecoveryError("route_changed"), source, unsent.model, unsent.turn)
	}
	reason = "client_model"
	if unsent.model != "" && unsent.model != h.clientModel {
		return err
	}
	reason = "principal_or_owner"
	scope := openAIAgentRecoveryFromContext(r.service.WithOpenAIAgentMessageRecovery(r.ctx, r.c, source, r.session, h.anchor.model))
	if scope.userID <= 0 || scope.keyID <= 0 || scope.userID != h.anchor.user || scope.keyID != h.anchor.key || scope.groupID != h.anchor.group || scope.session != h.anchor.session || scope.lookupErr != nil || scope.conflict || scope.disallowLearning {
		return err
	}
	reason = "current_input_unsupported"
	if scope.protectsDispatch() {
		return openAIWSUnsentAgentTurn(scope.dispatch.refuse(), source, unsent.model, unsent.turn)
	}
	delta, ok := openAIWSPlainItems(source)
	if !ok {
		return err
	}
	all := delta
	if !openAIWSRawItemsHasPrefix(delta, h.committed) {
		all = combineOpenAIWSReplayItems(h.committed, delta)
	}
	reason = "history_limit"
	all, ok = openAIWSHistoryCopy(all)
	if !ok {
		return err
	}
	reason = "serialization"
	expanded, e := setOpenAIWSPayloadInputSequence(source, all, true)
	if e != nil {
		return err
	}
	reason = "tool_pairing"
	if _, why := inspectOpenAIWSCompletedTools(expanded); why != "" {
		return err
	}
	// Every executed historical call must be one actually delivered on this
	// manager with a successful terminal verdict, including encrypted anchors.
	reason = "tool_provenance"
	clientReportedHistory := false
	recoveryPolicy, hasPolicy := any(r.service.cfg).(interface{ OpenAIWSClientHistoryRecoveryEnabled() bool })
	allowClientHistory := hasPolicy && recoveryPolicy.OpenAIWSClientHistoryRecoveryEnabled()
	for _, item := range gjson.GetBytes(expanded, "input").Array() {
		kind := item.Get("type").String()
		if kind != "function_call" && kind != "custom_tool_call" {
			continue
		}
		fp, valid := openAIToolFingerprint(item)
		proof, found := r.deliveredTools[h.anchor.model+"\x00"+item.Get("call_id").String()]
		if !valid {
			return err
		}
		if !found || proof.conflicted || proof.fingerprint != fp || proof.accountID != h.anchor.account || proof.config != h.anchor.config {
			if !allowClientHistory {
				return err
			}
			clientReportedHistory = true
		}
	}
	reason = "tool_declarations"
	if !gjson.GetBytes(expanded, "tools").Exists() && len(h.tools) > 0 {
		expanded, e = sjson.SetRawBytes(expanded, "tools", h.tools)
		if e != nil {
			return err
		}
	}
	reason = "readable_intent"
	if !openAI409HasReadableIntent(expanded) {
		return err
	}
	// Completed calls become inert history, so a replacement provider cannot
	// execute the original tool call again. Only verified pairs stay lossless.
	reason = "projection"
	expanded, e = projectOpenAIToolHistory(expanded, openAIToolHistoryOptions{
		verified: !clientReportedHistory, current: all[len(h.committed):],
	})
	if e != nil {
		return err
	}
	expanded, e = sjson.DeleteBytes(expanded, "previous_response_id")
	if e != nil || len(expanded) > openAIWSLocalHistoryLimit {
		return err
	}
	restored = true
	copy := *unsent
	copy.body = expanded
	h.ready = false // proof consumed once; no reuse after any downstream failure
	return &openAIWSRestoredUnsentError{&copy}
}

// Budget retained context across all sockets; exhaustion only disables this
// optional restoration path. It never rejects normal forwarding or drops bytes.
func (r *openAIWSAgentRecovery) accountLocalHistory() {
	h := &r.localHistory
	wanted := int64(len(h.tools) + 3*h.outputBytes)
	for _, set := range [][]json.RawMessage{h.pending, h.committed} {
		for _, v := range set {
			wanted += int64(len(v))
		}
	}
	delta := wanted - r.historyReserved
	if delta > 0 {
		for {
			old := openAIWSLocalHistoryBytes.Load()
			if old+delta > 128<<20 {
				r.localHistory = openAIWSLocalHistory{diagnostic: "budget_limit"}
				openAIWSLocalHistoryBytes.Add(-r.historyReserved)
				r.historyReserved = 0
				return
			}
			if openAIWSLocalHistoryBytes.CompareAndSwap(old, old+delta) {
				break
			}
		}
	} else {
		openAIWSLocalHistoryBytes.Add(delta)
	}
	r.historyReserved = wanted
}

func openAIWSHasOpaqueField(value gjson.Result, depth int) bool {
	if depth > 64 {
		return true
	}
	if !value.IsObject() && !value.IsArray() {
		return false
	}
	opaque := false
	value.ForEach(func(key, child gjson.Result) bool {
		opaque = key.String() == "encrypted_content" || openAIWSHasOpaqueField(child, depth+1)
		return !opaque
	})
	return opaque
}

// Kept with the manager: protocol regression baselines may restore an older
// bridge collector, while this socket history still needs terminal authority.
type openAIWSLocalOutput struct {
	items, final []json.RawMessage
	seen         map[string]bool
	pending      map[int64]bool
}

// A nonempty final output is authoritative. For an empty terminal, each
// observed stream index still needs its own complete output_item.done.
func (o *openAIWSLocalOutput) trackStream(event string, payload []byte) {
	if event != "response.output_item.added" && event != "response.output_item.done" &&
		event != "response.content_part.added" && !strings.HasSuffix(event, ".delta") {
		return
	}
	index, err := strconv.ParseInt(gjson.GetBytes(payload, "output_index").Raw, 10, 64)
	if event == "response.output_item.done" {
		if err == nil && index >= 0 {
			delete(o.pending, index)
		}
		return
	}
	if o.pending == nil {
		o.pending = make(map[int64]bool)
	}
	// Match the socket's tool evidence bound. An ambiguous index or an
	// excessive number of unfinished items requires an authoritative final.
	if err != nil || index < 0 || (len(o.pending) >= 1024 && !o.pending[index]) {
		index = -1
	}
	o.pending[index] = true
}

func (o *openAIWSLocalOutput) AddEvent(event string, payload []byte) {
	var items []gjson.Result
	if event == "response.output_item.done" {
		items = []gjson.Result{gjson.GetBytes(payload, "item")}
	}
	if (event == "response.completed" || event == "response.done") && openAIAgentCompletedResponse(payload, true) {
		items = gjson.GetBytes(payload, "response.output").Array()
		if len(items) > 0 {
			o.final = []json.RawMessage{}
			for _, v := range items {
				o.final = append(o.final, append(json.RawMessage(nil), v.Raw...))
			}
		}
	}
	for _, v := range items {
		key := v.Get("id").String()
		if key == "" {
			key = v.Get("call_id").String()
		}
		if key == "" {
			key = v.Raw
		}
		if o.seen == nil {
			o.seen = map[string]bool{}
		}
		if !o.seen[key] {
			o.seen[key] = true
			o.items = append(o.items, append(json.RawMessage(nil), v.Raw...))
		}
	}
}

// This representation is used only by the optional, connection-local history.
// The live request is unchanged. Completed delivery, response/principal scope,
// per-tool proof and explicit unsent admission remain required at restoration.
func openAIWSReadableHistoryItems(body []byte) ([]json.RawMessage, string) {
	return openAIWSHistoryItems(body, false)
}

func openAIWSHistoryItems(body []byte, validatedTools bool) ([]json.RawMessage, string) {
	if len(body) > openAIWSLocalHistoryLimit {
		return nil, "input_limit"
	}
	if !utf8.Valid(body) || !openAIEncryptedJSONUnambiguous(body) {
		return nil, "invalid_json"
	}
	body, reason := NormalizeOpenAIClientToolInputs(body, body)
	if reason != "" {
		return nil, reason
	}
	hasReasoning := false
	for _, item := range gjson.GetBytes(body, "input").Array() {
		hasReasoning = hasReasoning || item.Get("type").String() == "reasoning"
	}
	if hasReasoning {
		var err error
		body, err = prepareOpenAI409ReadableReplay(body)
		if err != nil || len(body) > openAIWSLocalHistoryLimit {
			return nil, "reasoning_normalization"
		}
	}
	input := gjson.GetBytes(body, "input")
	var items []json.RawMessage
	if input.Type == gjson.String {
		raw, _ := json.Marshal(map[string]any{"type": "message", "role": "user", "content": input.String()})
		items = []json.RawMessage{raw}
	} else if input.IsArray() {
		for _, item := range input.Array() {
			items = append(items, json.RawMessage(item.Raw))
		}
	} else {
		return nil, "input_shape"
	}
	size := 0
	for i, raw := range items {
		item := gjson.ParseBytes(raw)
		kind := item.Get("type").String()
		if kind == "agent_message" {
			if !openAI409ReadableText(item.Get("content")) && !openAI409ReadableText(item.Get("summary")) {
				return nil, "agent_envelope_unreadable"
			}
			// Reuse the existing lossy-envelope projection with the same caller's
			// readable text as its intent gate. Only the projected original agent item
			// is retained; the temporary guard message never enters replay history.
			intent := item.Get("content")
			if !openAI409ReadableText(intent) {
				intent = item.Get("summary")
			}
			guard, err := json.Marshal(map[string]json.RawMessage{"type": json.RawMessage(`"message"`), "role": json.RawMessage(`"user"`), "content": json.RawMessage(intent.Raw)})
			if err != nil {
				return nil, "serialization"
			}
			wrapped := append(append(append(append([]byte(`{"input":[`), guard...), ','), raw...), ']', '}')
			cleaned, changed := omitOpenAIHistoricalCiphertext(wrapped)
			normalized := gjson.GetBytes(cleaned, "input.1")
			if !changed || !normalized.IsObject() {
				return nil, "agent_envelope_unreadable"
			}
			raw = json.RawMessage(normalized.Raw)
		} else if kind == "compaction" || kind == "compaction_summary" || kind == "item_reference" {
			// Assistant attribution prevents a history placeholder from becoming a task.
			content := openAIHistoricalCiphertextOmitted
			if kind != "item_reference" {
				var metadata map[string]any
				if err := decodeOpenAIJSONUseNumber(raw, &metadata); err != nil {
					return nil, "serialization"
				}
				readable, err := json.Marshal(openAI409ReadableMetadata(map[string]any{"content": metadata["content"], "summary": metadata["summary"]}))
				if err != nil {
					return nil, "serialization"
				}
				content = "Historical compaction context (JSON): " + string(readable) + "\n" + openAIHistoricalCiphertextOmitted
			}
			var err error
			raw, err = json.Marshal(map[string]any{"type": "message", "role": "assistant", "content": content})
			if err != nil {
				return nil, "serialization"
			}
		}
		if !(validatedTools && kind == "additional_tools") && !openAIWSPlainItem(raw) {
			return nil, openAIWSHistoryItemFailure(item)
		}
		size += len(raw)
		if size > openAIWSLocalHistoryLimit {
			return nil, "input_limit"
		}
		items[i] = raw
	}
	return items, ""
}

// Fixed enums only: unknown type names, roles and user content never enter logs.
func openAIWSHistoryItemFailure(item gjson.Result) string {
	if !item.IsObject() {
		return "item_shape"
	}
	if openAIWSHasOpaqueField(item, 0) {
		return "opaque_item"
	}
	switch item.Get("type").String() {
	case "", "message":
		switch item.Get("role").String() {
		case "user", "assistant", "system", "developer":
			return "message_nontext"
		default:
			return "message_role"
		}
	case "function_call", "custom_tool_call":
		return "tool_call_shape"
	case "function_call_output", "custom_tool_call_output":
		if item.Get("call_id").Type != gjson.String || item.Get("call_id").String() == "" {
			return "tool_result_identity"
		}
		return "tool_result_nontext"
	case "agent_message":
		return "agent_envelope"
	case "tool_search_call", "tool_search_output":
		return "tool_search_history"
	case "web_search_call":
		return "web_search_history"
	case "image_generation_call":
		return "image_history"
	default:
		return "unknown_item"
	}
}

// The operator may choose to restart from the authenticated caller's readable
// history when old provider/tool records are unavailable. This is not a proof:
// original records are neither trusted nor repaired, and historical calls are
// carried only as user-supplied data. Callers invoke this exclusively before
// dispatch and run the normal current-turn authorization/moderation again.
func (s *OpenAIGatewayService) restartOpenAIWSClientReadableHistory(ctx context.Context, c *gin.Context, body []byte, session, model string, cause error) (context.Context, []byte, bool) {
	if s == nil || s.cfg == nil || s.settingService == nil || ctx.Err() != nil {
		return ctx, body, false
	}
	// Historical CI overlays may restore a Config predating this optional policy.
	policy, ok := any(s.cfg).(interface{ OpenAIWSClientHistoryRecoveryEnabled() bool })
	if !ok || !policy.OpenAIWSClientHistoryRecoveryEnabled() || !s.settingService.IsOpenAI409OmitEncryptedHistoryEnabled(ctx) {
		return ctx, body, false
	}
	var refusal *OpenAIAgentRecoveryError
	if !errors.As(cause, &refusal) {
		return ctx, body, false
	}
	switch refusal.Reason {
	case "owner_conflict", "owner_unavailable", "route_changed":
	default:
		return ctx, body, false
	}
	keyID := getAPIKeyIDFromContext(c)
	if keyID <= 0 || openAIReadableRecoveryUser(c, keyID) <= 0 || len(body) > openAIWSLocalHistoryLimit {
		return ctx, body, false
	}
	if s.protectsAgentDispatch(c, body) {
		return ctx, body, false
	}
	initial := openAIAgentRecoveryFromContext(ctx)
	pilot := wsContinuity(ctx)
	first := pilot.history && initial != nil && pilot.initial == initial
	// A pending delivery, mismatched fingerprint, changed task or failed
	// lookup may never be treated as an absent proof by the pilot.
	if first && (initial.conflict || initial.lookupErr != nil || initial.toolProofStatus == openAIToolProofRejected) {
		return ctx, body, false
	}
	items, failure := openAIWSReadableHistoryItems(body)
	var repair *openAIWSHistoryRepair
	if failure != "" {
		if refusal.diagnostic != nil {
			refusal.diagnostic.historyFailure = failure
		}
		if !first || initial.toolProofStatus != openAIToolProofMissing || initial.delivery != nil ||
			initial.omittedHistory {
			return ctx, body, false
		}
		items, failure = openAIWSReportedItems(body)
		if failure != "" {
			if refusal.diagnostic != nil {
				refusal.diagnostic.historyFailure = failure
				if failure == "task_missing" {
					refusal.Reason = "tool_goal_required"
					refusal.diagnostic.subreason = "task_missing"
				}
			}
			return ctx, body, false
		}
		repair = &openAIWSHistoryRepair{source: openAIAgentRecoveryInputDigest(body)}
	}
	clean, err := setOpenAIWSPayloadInputSequence(body, items, true)
	if err != nil || !openAI409HasReadableIntent(clean) {
		return ctx, body, false
	}
	// Only complete, unambiguous call/result pairs are history. Unknown pending
	// tool work is never submitted to a replacement provider as executable work.
	if _, why := inspectOpenAIWSCompletedTools(clean); why != "" {
		return ctx, body, false
	}
	clean, err = projectOpenAIToolHistory(clean, openAIToolHistoryOptions{})
	if err != nil {
		return ctx, body, false
	}

	for _, field := range []string{"previous_response_id", "conversation"} {
		clean, err = sjson.DeleteBytes(clean, field)
		if err != nil {
			return ctx, body, false
		}
	}
	if len(clean) > openAIWSLocalHistoryLimit {
		return ctx, body, false
	}
	next := context.WithValue(ctx, openAIReadableShadowContextKey{}, (*openAIReadableShadowObservation)(nil))
	next = context.WithValue(next, openAIGuardianParentAffinityContextKey{}, openAIGuardianParentAffinity{})
	next = WithOpenAIEncryptedReasoningAffinity(next, clean)
	next = s.WithOpenAIWSAgentRecovery(next, c, clean, session, model)
	r := openAIAgentRecoveryFromContext(next)
	r.omittedHistory = true
	r.omittedSource = nil
	if repair != nil {
		r.historyRepair = repair
		r.omittedSource, r.toolProofs = initial, initial.toolProofs
		next = WithRecoveredContextPrivacy(next)
	}
	r.inputDigest = openAIAgentRecoveryInputDigest(clean)
	r.replayControlsDigest = openAI409ControlsDigest(clean)
	r.controlFingerprints = openAI409FingerprintControls(clean)
	return next, clean, true
}
