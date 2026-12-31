package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/pkg/jsonfast"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

// These are compatibility observations, not plaintext history or a substitute
// for admission. Redis shares them when available; local adapters expire them
// with affinity. Neither storage mode can reconstruct unknown task contents.
// An old/first-seen payload has no observation and follows ordinary admission.
const openAIAgentRecoveryMaxEntries = 65536

type openAIAgentRecoveryContextKey struct{}
type openAIMultiAgentContextKey struct{}

type openAIAgentRecoveryBinding struct {
	accountID  int64
	config     [32]byte
	wire       [32]byte
	expiresAt  time.Time
	conflicted bool
	pending    string
	failed     bool
}

type openAIAgentRecoveryState struct {
	mu         sync.Mutex
	bindings   map[[32]byte]openAIAgentRecoveryBinding
	toolProofs map[string]openAIToolLocalRecord
	toolEpochs map[string]openAIToolLocalRecord
}

type openAIAgentRecoveryRequest struct {
	dispatchParent       *openAIAgentRecoveryRequest // read-only proof, never published under the child's session
	dispatch             *openAIAgentDispatch
	dispatchMetadata     *openAIDispatchMetadataProjection
	metadataAccountID    int64
	httpRepair           *openAIHTTPRepair
	historyRepair        *openAIWSHistoryRepair
	toolProofStatus      openAIToolProofStatus
	preferNativeAgent    bool // metadata alone is a preference, not a transport requirement
	omitted400History    bool // one authorized, same-route HTTP 400 history replacement
	retry400Route        *openAIAgentRecoveryBinding
	omittedHistory       bool // explicit Beta sanitization; only proven native HTTP quota refusals may switch accounts
	disableOwnerBinding  bool
	previousResponseID   string
	inputDigest          [32]byte
	httpProjection       *openAI409ProjectionDigest // immutable; never used for final wire validation
	replaySource         []byte                     // immutable pre-builder source, never a retry's mutable wire
	nativeInputDigest    [32]byte
	nativeReplayPrepared bool
	nativeAccountID      int64
	replayControlsDigest [32]byte
	apiControlsDigest    [32]byte
	controlFingerprints  openAI409ControlFingerprints
	apiFingerprints      openAI409ControlFingerprints
	apiInputDigest       [32]byte
	apiReplayPrepared    bool
	oauthInputDigest     [32]byte
	oauthControlsDigest  [32]byte
	oauthFingerprints    openAI409ControlFingerprints
	oauthReplayPrepared  bool
	omittedSource        *openAIAgentRecoveryRequest
	shadowModel          string // original requested model, independent of account/channel projection
	shadowReadableIntent bool
	shadowCandidate      *openAIReadableShadow
	shadowEligible       bool
	shadowSource         []byte
	shadowOutputSafe     bool
	shadowUnsafeOutput   bool
	shadowFences         map[string]string
	shadowObservation    *openAIReadableShadowObservation
	keyID                int64
	userID               int64
	httpResponsePointer  bool
	httpChildHistory     bool // authenticated child with explicit session and no provider state
	delivery             *openAIAgentRecoveryDelivery
	outputs              [][32]byte
	disallowLearning     bool
	nativeCompaction     bool
	lookupErr            error
	toolResult           bool
	known                map[[32]byte]bool
	keys                 [][32]byte
	items                [][32]byte
	owner                *openAIAgentRecoveryBinding
	conflict             bool
	mixedOwners          bool // different completed producers, not a delivery conflict
	groupID              int64
	model                string
	session              string

	toolProofs             map[string]openAIToolProofSnapshot
	diagnostics            openAIRecoveryDiagnostics
	completedOwners        map[[32]byte]openAIAgentRecoveryBinding
	requireCompletedOwners bool // mixed WS omission retains each original completed route
}

// WithOpenAIAgentMessageRecovery observes only opaque item identities. A route
// becomes eligible for transparent continuation only after this same key,
// group, session and model consumed or generated the intact items on native
// HTTP Responses. Generated ownership routes the first consumption back to its
// producer; it cannot prove a provider will accept its own output in the future.
// Ordinary sticky writes, HTTP 200 and reasoning are not proof.
func (s *OpenAIGatewayService) WithOpenAIAgentMessageRecovery(ctx context.Context, c *gin.Context, body []byte, sessionHash, model string) context.Context {
	request := &openAIAgentRecoveryRequest{groupID: getOpenAIGroupIDFromContext(c), model: model, session: sessionHash}
	var prevRespRaw, modelRaw, inputRaw []byte
	var hasPrevResp, hasModel, hasInput bool
	topOK := jsonfast.ScanObjectFields(body, func(key, quoted []byte, needsDecode bool, start, end int) bool {
		switch {
		case !hasPrevResp && jsonfast.KeyEquals(key, quoted, needsDecode, "previous_response_id"):
			prevRespRaw, hasPrevResp = body[start:end], true
		case !hasModel && jsonfast.KeyEquals(key, quoted, needsDecode, "model"):
			modelRaw, hasModel = body[start:end], true
		case !hasInput && jsonfast.KeyEquals(key, quoted, needsDecode, "input"):
			inputRaw, hasInput = body[start:end], true
		}
		return !(hasPrevResp && hasModel && hasInput)
	})
	if topOK {
		if hasPrevResp {
			if v, vok := jsonfast.DecodeStringValue(prevRespRaw); vok {
				request.previousResponseID = strings.TrimSpace(v)
			} else {
				request.previousResponseID = strings.Clone(strings.TrimSpace(gjson.ParseBytes(prevRespRaw).String()))
			}
		}
		if hasModel {
			if v, vok := jsonfast.DecodeStringValue(modelRaw); vok {
				request.shadowModel = v
			} else {
				request.shadowModel = strings.Clone(gjson.ParseBytes(modelRaw).String())
			}
		}
	} else {
		root := parseRawJSONView(body)
		request.previousResponseID = strings.Clone(strings.TrimSpace(root.Get("previous_response_id").String()))
		request.shadowModel = strings.Clone(root.Get("model").String())
	}
	keyID := getAPIKeyIDFromContext(c)
	request.keyID = keyID
	request.userID = openAIReadableRecoveryUser(c, keyID)
	request.httpResponsePointer = openAIAgentRecoveryHTTPUser(c, keyID) > 0
	if strings.TrimSpace(request.shadowModel) == "" {
		// A follow-up WS frame may legally inherit its client model. Use the
		// authenticated current-frame preflight value, never the mapped model
		// argument or the connection's initial model after an explicit switch.
		request.shadowModel = openAIWSRecoveryClientModelFromContext(c)
	}
	request.shadowReadableIntent = openAI409HasReadableIntent(body)
	request.shadowObservation, _ = ctx.Value(openAIReadableShadowContextKey{}).(*openAIReadableShadowObservation)
	if request.shadowObservation != nil {
		request.shadowFences = request.shadowObservation.fences
	}
	request.nativeCompaction = isOpenAINativeCompactionV2(c)
	request.disallowLearning = isOpenAIResponsesCompactPath(c) || request.nativeCompaction
	request.disableOwnerBinding = !request.disallowLearning && request.previousResponseID == "" &&
		(s == nil || !s.settingService.IsOpenAI409OmitEncryptedHistoryEnabledCached(ctx))
	// A readable rebuild can remove the last agent_message and clear parent
	// affinity. Keep the original transport requirement through selection.
	hasAgentMessageHint := bytes.Contains(body, []byte("agent_message")) || jsonfast.HasASCIIIdentUnicodeEscape(body)
	if request.shadowObservation != nil || (hasAgentMessageHint && hasOpenAIAgentInput(body)) {
		ctx = context.WithValue(ctx, openAIMultiAgentContextKey{}, true)
	} else if IsCodexSubagentRequest(c, body) {
		view := openAIRequestPayloadView(body)
		input := view.Get("input")
		if !request.disallowLearning && request.previousResponseID == "" && view.Get("previous_response_id").Type == gjson.Null &&
			view.Get("conversation").Type == gjson.Null && (input.Type == gjson.String || input.IsArray()) &&
			!input.Get(`#(type=="item_reference")`).Exists() {
			request.preferNativeAgent = true
		} else {
			ctx = context.WithValue(ctx, openAIMultiAgentContextKey{}, true)
		}
	}
	if hasAgentMessageHint && !request.disallowLearning {
		request.dispatch = s.agentDispatch(body, request.groupID)
	}
	if request.protectsDispatch() {
		// A protected native dispatch never opts out of an existing owner.
		request.disableOwnerBinding = false
		if keyID <= 0 || sessionHash == "" || model == "" || request.dispatch.invalid {
			request.lookupErr = request.dispatch.refuse()
			return context.WithValue(ctx, openAIAgentRecoveryContextKey{}, request)
		}
		request.replayControlsDigest = openAI409ControlsDigest(body)
		request.controlFingerprints = openAI409FingerprintControls(body)
	}
	if s == nil || keyID <= 0 || sessionHash == "" || model == "" {
		return context.WithValue(ctx, openAIAgentRecoveryContextKey{}, request)
	}
	if scope, ok := ctx.Value(openAIHTTPContinuityKey{}).(openAIHTTPContinuity); ok && scope.repair != nil {
		// Keep the producer bound during ordinary scheduling, and freeze the
		// audited input before any account-specific projection.
		repair := scope.repair
		request.httpRepair = repair
		request.disableOwnerBinding = false
		request.owner = &repair.owner
		request.omittedHistory = true
		request.replayControlsDigest = repair.controls
		request.controlFingerprints = openAI409FingerprintControls(body)
		if request.disallowLearning || request.previousResponseID != "" || request.shadowObservation != nil ||
			repair.principal != request.toolKey(CyberSessionExplicitBlockKey(keyID, c, body)) ||
			repair.input != openAIAgentRecoveryInputDigest(body) || repair.controls != openAI409ControlsDigest(body) {
			request.lookupErr = openAIAgentRecoveryError("wire_changed")
			return context.WithValue(ctx, openAIAgentRecoveryContextKey{}, request)
		}
	}
	if hasAgentMessageHint && (!utf8.Valid(body) || !openAIEncryptedJSONUnambiguous(body)) {
		request.conflict = true
		request.diagnostics.subreason = "input_invalid"
		return context.WithValue(ctx, openAIAgentRecoveryContextKey{}, request)
	}
	if hasAgentMessageHint {
		if topOK {
			if hasInput {
				request.items = openAIAgentRecoveryDigestsFromRaw(inputRaw)
			}
		} else {
			request.items = openAIAgentRecoveryItemDigests(body)
		}
	}
	if _, child := openAIGuardianParentAffinityFromContext(ctx); child && request.httpResponsePointer &&
		len(request.items) > 0 && !request.disallowLearning && s.agentDispatchMode(request.groupID) == "enforce" {
		request.httpChildHistory = explicitOpenAIRequestSessionID(c, body) != "" && !openAI409HasProviderState(body)
	}
	request.diagnostics.tools, _ = inspectOpenAIWSCompletedTools(body)
	request.dispatchMetadata = request.freezeDispatchMetadata(c, body)
	request.diagnostics.shadow, _ = ctx.Value(openAIRecoveryShadowStateKey{}).(openAIRecoveryShadowState)
	request.diagnostics.owners = openAIRecoveryOwnerCounts{observed: true, total: len(request.items), unexamined: len(request.items)}
	if request.preservesHistory() {
		if topOK && hasInput {
			request.inputDigest = openAIAgentRecoveryInputDigestFromRaw(inputRaw)
		} else {
			request.inputDigest = openAIAgentRecoveryInputDigest(body)
		}
		// The protected native projection uses only the immutable digests.
		// Keep an additional full input copy only for the older replay path.
		if !request.protectsDispatch() {
			request.replaySource = append([]byte(nil), body...)
		}
	}
	if request.diagnostics.tools.results > 0 {
		request.toolResult = true
	} else if bytes.Contains(body, []byte("_call_output")) || bytes.Contains(body, []byte("tool_search_output")) || jsonfast.HasASCIIIdentUnicodeEscape(body) {
		if topOK && hasInput {
			if found, ok := openAIInputHasToolCallOutputFast(inputRaw); ok {
				request.toolResult = found
			} else {
				parseRawJSONView(inputRaw).ForEach(func(_, item gjson.Result) bool {
					request.toolResult = request.toolResult || isCodexToolCallOutputItemType(item.Get("type").String())
					return !request.toolResult
				})
			}
		} else if !topOK {
			parseRawJSONView(body).Get("input").ForEach(func(_, item gjson.Result) bool {
				request.toolResult = request.toolResult || isCodexToolCallOutputItemType(item.Get("type").String())
				return !request.toolResult
			})
		}
	}
	for _, item := range request.dispatchOwnerItems() {
		request.keys = append(request.keys, request.itemKey(item))
	}
	request.diagnostics.owners.total, request.diagnostics.owners.unexamined = len(request.keys), len(request.keys)
	state := &s.agentMessageRecovery
	shared, _ := s.cache.(OpenAIAgentRecoveryCache)
	storeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for _, key := range request.keys {
		binding, found, err := s.awaitOpenAIAgentRecovery(storeCtx, shared, state, key)
		request.diagnostics.owners.observe(binding, found, err)
		if err != nil {
			detail := openAIRecoveryOwnerDetail(binding, found)
			var recovery *OpenAIAgentRecoveryError
			if errors.As(err, &recovery) && recovery.Reason == "store_unavailable" {
				detail = "owner_lookup_unavailable"
			}
			request.lookupErr = withOpenAIRecoveryDiagnostics(err, request, detail)
			break
		}
		if !found {
			continue
		}
		if binding.conflicted {
			request.conflict = true
			request.diagnostics.subreason = "owner_record_conflicted"
			break
		}
		if request.ownerBindingRequired() && !sameOpenAIAgentRecoveryRoute(*request.owner, binding) {
			// Keep scanning: a later item may carry a pending/failed/conflict
			// fence. Completed route differences alone may be rebuilt explicitly.
			request.mixedOwners = true
		}
		if request.known == nil {
			request.known = make(map[[32]byte]bool)
		}
		request.known[key] = true
		if request.completedOwners == nil {
			request.completedOwners = make(map[[32]byte]openAIAgentRecoveryBinding)
		}
		request.completedOwners[key] = binding
		copy := binding
		request.owner = &copy
	}
	s.resolveDispatchParent(storeCtx, request, shared)
	return context.WithValue(ctx, openAIAgentRecoveryContextKey{}, request)
}

// This proof is private to the before-write route check. A public conflict code,
// a subset of completed items or a last-item owner cannot authorize omission.
func (r *openAIAgentRecoveryRequest) hasCompletedMixedOwners() bool {
	if r == nil || !r.mixedOwners || r.conflict || r.lookupErr != nil || len(r.keys) < 2 {
		return false
	}
	for _, key := range r.keys {
		binding, found := r.completedOwners[key]
		if !found || !r.known[key] || binding.pending != "" || binding.failed || binding.conflicted {
			return false
		}
	}
	return true
}

func (r *openAIAgentRecoveryRequest) completedOwnerUnchanged(key [32]byte, actual openAIAgentRecoveryBinding, found bool) bool {
	// A WS restart has no owner. A protected HTTP assignment still requires
	// its original owner even when its tool history is carried as inert data.
	if r.toolProofStatus == openAIToolProofMissing && !r.protectsDispatch() {
		return !found
	}
	if !r.requireCompletedOwners {
		return true
	}
	expected, known := r.completedOwners[key]
	return known && found && actual.pending == "" && !actual.failed && !actual.conflicted && sameOpenAIAgentRecoveryRoute(expected, actual)
}

func hasOpenAIAgentInput(body []byte) bool {
	input := openAIRequestPayloadView(body).Get("input")
	if input.IsObject() {
		return input.Get("type").String() == "agent_message"
	}
	return input.IsArray() && input.Get(`#(type=="agent_message")`).Exists()
}

func openAIAgentRecoveryFromContext(ctx context.Context) *openAIAgentRecoveryRequest {
	request, _ := ctx.Value(openAIAgentRecoveryContextKey{}).(*openAIAgentRecoveryRequest)
	return request
}

func openAIAgentRecoveryBound(ctx context.Context) bool {
	request := openAIAgentRecoveryFromContext(ctx)
	// Evidence still requires native integrity/delivery protection in opt-out
	// mode. This must not be used to decide whether to pin the producer account.
	return request != nil && (request.owner != nil || request.conflict || request.mixedOwners || request.lookupErr != nil || request.preservesHistory() || request.previousResponseID != "")
}

// Preserve full-history portability unless explicit readable recovery is enabled.
// Response anchors and compaction still require their recorded account.
func (r *openAIAgentRecoveryRequest) canSwitchAccount() bool {
	return r != nil && r.disableOwnerBinding && !r.disallowLearning && r.previousResponseID == ""
}

func (r *openAIAgentRecoveryRequest) ownerBindingRequired() bool {
	return r != nil && r.owner != nil && !r.canSwitchAccount()
}

func (r *openAIAgentRecoveryRequest) preservesHistory() bool {
	return r != nil && (r.protectsDispatch() || r.omitted400History || r.omittedHistory || (r.disableOwnerBinding && len(r.items) > 0))
}

func openAIAgentRecoveryPreservesHistory(ctx context.Context) bool {
	return openAIAgentRecoveryFromContext(ctx).preservesHistory()
}

// Keep the complete input, including ordinary history and executed tool
// results. Only JSON object-key ordering is ignored, never array order/numbers.
func openAIAgentRecoveryInputDigest(body []byte) [32]byte {
	if len(body) == 0 {
		return [32]byte{}
	}
	var inputRaw []byte
	found := false
	ok := jsonfast.ScanObjectFields(body, func(key, quoted []byte, needsDecode bool, start, end int) bool {
		if !found && jsonfast.KeyEquals(key, quoted, needsDecode, "input") {
			inputRaw = body[start:end]
			found = true
			return false
		}
		return true
	})
	if ok {
		if !found {
			return [32]byte{}
		}
		return openAIAgentRecoveryInputDigestFromRaw(inputRaw)
	}
	raw := gjson.GetBytes(body, "input").Raw
	if raw == "" {
		return [32]byte{}
	}
	return openAIAgentRecoveryInputDigestFromRaw([]byte(raw))
}

func openAIAgentRecoveryInputDigestFromRaw(inputRaw []byte) [32]byte {
	if len(inputRaw) == 0 {
		return [32]byte{}
	}
	if digest, ok := jsonfast.CanonicalSHA256(inputRaw); ok {
		return digest
	}
	return [32]byte{}
}

func openAIInputHasToolCallOutputFast(inputRaw []byte) (bool, bool) {
	if len(inputRaw) == 0 || inputRaw[0] != '[' {
		return false, true
	}
	found := false
	itemErr := false
	_, arrOK := jsonfast.StreamArrayItemsFrom(inputRaw, 0, func(itemStart int) (int, bool) {
		if itemStart >= len(inputRaw) || inputRaw[itemStart] != '{' {
			return 0, true
		}
		var typeRaw []byte
		var hasType bool
		itemEnd, objOK := jsonfast.ScanObjectFieldsFrom(inputRaw, itemStart, func(k, q []byte, nd bool, s, e int) bool {
			if !hasType && jsonfast.KeyEquals(k, q, nd, "type") {
				typeRaw, hasType = inputRaw[s:e], true
			}
			return true
		})
		if !objOK {
			itemErr = true
			return 0, false
		}
		if hasType {
			if v, vok := jsonfast.StringValueView(typeRaw); vok {
				if isCodexToolCallOutputItemType(v) {
					found = true
					return 0, false
				}
			} else if isCodexToolCallOutputItemType(gjson.ParseBytes(typeRaw).String()) {
				found = true
				return 0, false
			}
		}
		return itemEnd, true
	})
	if !arrOK || itemErr {
		return false, false
	}
	return found, true
}

func (s *OpenAIGatewayService) preserveOpenAIAgentHistory(body []byte) bool {
	return s != nil && len(openAIAgentRecoveryItemDigests(body)) > 0
}

func openAIAgentRecoveryItemDigests(body []byte) [][32]byte {
	return openAIAgentRecoveryDigests(body, "input")
}

func openAIAgentRecoveryDigests(body []byte, path string) [][32]byte {
	if !bytes.Contains(body, []byte("agent_message")) && !jsonfast.HasASCIIIdentUnicodeEscape(body) {
		return nil
	}
	if !strings.Contains(path, ".") {
		var targetRaw []byte
		found := false
		ok := jsonfast.ScanObjectFields(body, func(key, quoted []byte, needsDecode bool, start, end int) bool {
			if !found && jsonfast.KeyEquals(key, quoted, needsDecode, path) {
				targetRaw = body[start:end]
				found = true
				return false
			}
			return true
		})
		if ok {
			if !found {
				return nil
			}
			return openAIAgentRecoveryDigestsFromRaw(targetRaw)
		}
	}
	return openAIAgentRecoveryDigestsFromResult(parseRawJSONView(body).Get(path))
}

func openAIAgentRecoveryDigestsFromRaw(raw []byte) [][32]byte {
	if len(raw) == 0 {
		return nil
	}
	var items [][32]byte
	visitObj := func(objRaw []byte) bool {
		var typeRaw, encRaw, contentRaw []byte
		var hasType, hasEnc, hasContent bool
		_, objOK := jsonfast.ScanObjectFieldsFrom(objRaw, 0, func(k, q []byte, nd bool, s, e int) bool {
			switch {
			case !hasType && jsonfast.KeyEquals(k, q, nd, "type"):
				typeRaw, hasType = objRaw[s:e], true
			case !hasEnc && jsonfast.KeyEquals(k, q, nd, "encrypted_content"):
				encRaw, hasEnc = objRaw[s:e], true
			case !hasContent && jsonfast.KeyEquals(k, q, nd, "content"):
				contentRaw, hasContent = objRaw[s:e], true
			}
			return true
		})
		if !objOK {
			return false
		}
		if !hasType || !jsonfast.StringValueEquals(typeRaw, "agent_message") {
			return true
		}
		opaque := false
		if hasEnc && len(encRaw) >= 2 && encRaw[0] == '"' {
			if v, vok := jsonfast.StringValueView(encRaw); vok && v != "" {
				opaque = true
			}
		}
		if !opaque && hasContent && len(contentRaw) > 0 && contentRaw[0] == '[' {
			_, arrOK := jsonfast.StreamArrayItemsFrom(contentRaw, 0, func(partStart int) (int, bool) {
				if partStart >= len(contentRaw) || contentRaw[partStart] != '{' {
					return 0, true
				}
				var pTypeRaw []byte
				var hasPType bool
				partEnd, pObjOK := jsonfast.ScanObjectFieldsFrom(contentRaw, partStart, func(k, q []byte, nd bool, s, e int) bool {
					if !hasPType && jsonfast.KeyEquals(k, q, nd, "type") {
						pTypeRaw, hasPType = contentRaw[s:e], true
					}
					return true
				})
				if !pObjOK {
					return 0, false
				}
				if hasPType && jsonfast.StringValueEquals(pTypeRaw, "encrypted_content") {
					opaque = true
					return 0, false
				}
				return partEnd, true
			})
			if !arrOK {
				return false
			}
		}
		if opaque {
			// Preserve exact encoding/json canonical digest for Redis key compatibility.
			decoder := json.NewDecoder(bytes.NewReader(objRaw))
			decoder.UseNumber()
			var value any
			if decoder.Decode(&value) == nil {
				canonical, err := json.Marshal(value)
				if err == nil {
					items = append(items, sha256.Sum256(canonical))
				}
			}
		}
		return true
	}

	switch raw[0] {
	case '[':
		itemOK := true
		_, arrOK := jsonfast.ForEachArrayItemFrom(raw, 0, func(start, end int) bool {
			if start < end && raw[start] == '{' {
				if !visitObj(raw[start:end]) {
					itemOK = false
					return false
				}
			}
			return true
		})
		if arrOK && itemOK {
			return items
		}
	case '{':
		if visitObj(raw) {
			return items
		}
	default:
		return nil
	}
	return openAIAgentRecoveryDigestsFromResult(parseRawJSONView(raw))
}

func openAIAgentRecoveryDigestsFromResult(input gjson.Result) [][32]byte {
	if !input.Exists() {
		return nil
	}
	var items [][32]byte
	visit := func(item gjson.Result) {
		if item.Get("type").String() != "agent_message" {
			return
		}
		opaque := item.Get("encrypted_content").Type == gjson.String && item.Get("encrypted_content").String() != ""
		item.Get("content").ForEach(func(_, part gjson.Result) bool {
			opaque = opaque || part.Get("type").String() == "encrypted_content"
			return true
		})
		if opaque {
			// Hash the entire original item, including author/recipient and the
			// readable envelope. Do not interpret/decrypt the opaque value.
			// Canonicalize JSON object order only; numbers remain exact. Normal
			// request transforms can reorder fields without changing the item.
			decoder := json.NewDecoder(strings.NewReader(item.Raw))
			decoder.UseNumber()
			var value any
			if decoder.Decode(&value) == nil {
				canonical, err := json.Marshal(value)
				if err == nil {
					items = append(items, sha256.Sum256(canonical))
				}
			}
		}
	}
	if input.IsArray() {
		input.ForEach(func(_, item gjson.Result) bool { visit(item); return true })
	} else if input.IsObject() {
		visit(input)
	}
	return items
}

func sameOpenAIAgentRecoveryRoute(a, b openAIAgentRecoveryBinding) bool {
	return a.accountID == b.accountID && a.config == b.config && a.wire == b.wire
}

func openAIAgentRecoveryConfig(account *Account, model string) [32]byte {
	// Exact routing/auth identity fails closed on rotation or route edits.
	// No credential or digest is logged, serialized externally or decrypted.
	value, _ := json.Marshal([]any{account.ID, account.Type, account.GetMappedModel(model),
		account.GetOpenAIBaseURL(), account.GetAPIProtocol(), account.GetChatGPTAccountID(),
		account.GetCredential("api_key"), account.GetCredential("access_token"),
		account.IsExcelBPSEnabledForModel(model), account.IsPrismBrowserEnabledForModel(model),
		account.IsOpenAIPassthroughEnabled(), account.IsCopilotSDKEnabled(), account.IsSIWCEnabled()})
	return sha256.Sum256(value)
}

func openAIAgentCompletedResponse(body []byte, nested bool) bool {
	completed, _ := openAIAgentCompletedResponseWithUnambiguous(body, nested)
	return completed
}

func openAIAgentCompletedResponseWithUnambiguous(body []byte, nested bool) (completed bool, unambiguous bool) {
	if !utf8.Valid(body) || !openAIEncryptedJSONUnambiguous(body) {
		return false, false
	}
	return openAIAgentCompletedResponseFromView(parseRawJSONView(body), nested), true
}

func openAIAgentCompletedResponseFromView(root gjson.Result, nested bool) bool {
	response := root
	if nested {
		response = root.Get("response")
	}
	return response.Get("status").String() == "completed" && response.Get("error").Type == gjson.Null
}

func (s *OpenAIGatewayService) checkOpenAIAgentRecoveryAccount(ctx context.Context, account *Account) error {
	request := openAIAgentRecoveryFromContext(ctx)
	if request == nil {
		return nil
	}
	if request.omitted400History && (request.retry400Route == nil || account == nil ||
		account.ID != request.retry400Route.accountID || openAIAgentRecoveryConfig(account, request.model) != request.retry400Route.config) {
		return openAIAgentRecoveryError("route_changed")
	}
	if request.lookupErr != nil {
		return request.lookupErr
	}
	if request.conflict {
		return openAIRecoveryDiagnosticError("owner_conflict", request.diagnostics.subreason, request)
	}
	if request.mixedOwners {
		detail := "owner_delivery_unknown"
		if request.hasCompletedMixedOwners() {
			detail = "mixed_completed_owners"
		}
		return openAIRecoveryDiagnosticError("owner_conflict", detail, request)
	}
	// Provider-side response state is never made portable by the agent policy,
	// even on a pointer-only request with no known opaque item owner.
	if request.previousResponseID != "" {
		owner, err := s.getOpenAIWSStateStore().GetResponseAccount(ctx, request.groupID, request.previousResponseID)
		if err != nil {
			return openAIAgentRecoveryError("store_unavailable")
		}
		if owner <= 0 || account == nil || owner != account.ID {
			return openAIAgentRecoveryError("owner_unavailable")
		}
		if request.httpResponsePointer && !account.IsOpenAIApiKey() {
			return openAIAgentRecoveryError("http_previous_response_unsupported")
		}
	}
	if !request.ownerBindingRequired() {
		return nil
	}
	if account == nil || account.ID != request.owner.accountID {
		return openAIAgentRecoveryError("owner_unavailable")
	}
	if openAIAgentRecoveryConfig(account, request.model) != request.owner.config {
		return openAIAgentRecoveryError("route_changed")
	}
	return nil
}

func (s *OpenAIGatewayService) checkOpenAIAgentRecoveryDispatch(ctx context.Context, c *gin.Context, account *Account, body []byte) error {
	if err := s.checkOpenAIAgentRecoveryAccount(ctx, account); err != nil {
		return err
	}
	if !openAIAgentRecoveryBound(ctx) {
		return nil
	}
	model := parseRawJSONView(body).Get("model").String()
	// Native remote compaction v2 stays on the proven HTTP Responses route and is
	// rechecked against the owner's exact wire at send time. The legacy
	// /responses/compact bridge rewrites the body and endpoint, so it remains
	// outside this contract.
	if !account.IsOpenAI() || account.HasManagedOpenAIConnections() || account.AuthConnectionID != "" ||
		(account.IsOpenAIPassthroughEnabled() && !openAI409UsesNativeAPIKey(ctx, account)) || account.IsCopilotSDKEnabled() || account.IsSIWCEnabled() ||
		account.IsExcelBPSEnabledForModel(model) || account.IsPrismBrowserEnabledForModel(model) ||
		isOpenAIResponsesCompactPath(c) ||
		(isOpenAINativeCompactionV2(c) && shouldForwardDeepSeekResponsesCompactViaChatCompletions(account, body)) ||
		shouldForwardDeepSeekResponsesLiteViaChatCompletions(account, body) ||
		s.resolveUpstreamProtocolFor(ctx, account, APIProtocolResponses, upstreamRoutingModel(account, body, "")) != APIProtocolResponses {
		return openAIAgentRecoveryError("route_changed")
	}
	return nil
}

func openAIAgentHistoryAccount(account *Account, model string) bool {
	return account != nil && account.IsOpenAI() && !account.HasManagedOpenAIConnections() && account.AuthConnectionID == "" &&
		!account.IsOpenAIPassthroughEnabled() && !account.IsCopilotSDKEnabled() && !account.IsSIWCEnabled() &&
		!account.IsExcelBPSEnabledForModel(model) && !account.IsPrismBrowserEnabledForModel(model)
}

// This gate is called only at the real native HTTP send, after routing,
// transformation, account revalidation and final credential/header selection.
// It captures the exact admitted route; success publication never re-reads a
// possibly changed account or reconstructs a task from an envelope.
func (s *OpenAIGatewayService) prepareOpenAIAgentRecoveryAttempt(ctx context.Context, account *Account, req *http.Request) (func(bool), error) {
	noop := func(bool) {}
	if ctx.Err() != nil {
		return noop, ctx.Err()
	}
	request := openAIAgentRecoveryFromContext(ctx)
	if request.protectsDispatch() && (request.keyID <= 0 || request.session == "" || request.model == "") {
		return noop, request.dispatch.refuse()
	}
	if request == nil || request.keyID <= 0 || request.session == "" || request.model == "" {
		return noop, nil
	}
	if request.disallowLearning {
		if request.nativeCompaction && (request.owner != nil || request.preservesHistory() || request.previousResponseID != "") {
			return noop, s.checkOpenAIAgentRecoveryCompaction(ctx, account, req)
		}
		return noop, nil
	}
	if request.delivery != nil {
		request.delivery.finish(false)
	}
	request.outputs = nil
	request.shadowOutputSafe = false
	request.shadowUnsafeOutput = false
	request.shadowCandidate = nil
	request.shadowEligible = false
	request.shadowSource = nil
	request.delivery = nil
	if err := s.checkOpenAIAgentRecoveryAccount(ctx, account); err != nil {
		return noop, err
	}
	if err := s.checkOpenAIReadableShadowObservation(ctx, request.shadowObservation); err != nil {
		return noop, withOpenAIRecoveryDiagnostics(err, request, "")
	}
	if err := s.recheckOpenAIToolProofs(ctx, request); err != nil {
		return noop, err
	}
	for original := request.omittedSource; original != nil; original = original.omittedSource {
		// Re-read every original item at the actual send, even though opaque
		// bytes were removed. Losing history must not lose a delivery fence.
		source := *original
		source.disableOwnerBinding = true
		var producer openAIAgentRecoveryBinding
		if original.protectsDispatch() && original.owner != nil && !original.mixedOwners {
			producer = *original.owner
			source.disableOwnerBinding = false
			if original.dispatchParent != nil {
				if err := s.checkOpenAIAgentRecoveryRecords(ctx, original.dispatchParent, producer); err != nil {
					return noop, err
				}
			}
		}
		if err := s.checkOpenAIAgentRecoveryRecords(ctx, &source, producer); err != nil {
			return noop, err
		}
	}
	// Managed credentials and adapters need their own route ownership contract.
	if !account.IsOpenAI() || account.HasManagedOpenAIConnections() || account.AuthConnectionID != "" ||
		(account.IsOpenAIPassthroughEnabled() && !openAI409UsesNativeAPIKey(ctx, account)) || account.IsCopilotSDKEnabled() || account.IsSIWCEnabled() {
		if request.owner != nil || request.preservesHistory() {
			return noop, openAIAgentRecoveryRefusal(ctx, "unsupported_adapter")
		}
		return noop, nil
	}
	if req.GetBody == nil {
		if !request.preservesHistory() && len(request.items) == 0 && request.owner == nil && request.previousResponseID == "" {
			return noop, nil
		}
		return noop, openAIAgentRecoveryRefusal(ctx, "body_unreadable")
	}
	reader, err := req.GetBody()
	if err != nil {
		if !request.preservesHistory() && len(request.items) == 0 && request.owner == nil && request.previousResponseID == "" {
			return noop, nil
		}
		return noop, openAIAgentRecoveryRefusal(ctx, "body_unreadable")
	}
	body, err := io.ReadAll(reader)
	_ = reader.Close()
	if err != nil {
		if !request.preservesHistory() && len(request.items) == 0 && request.owner == nil && request.previousResponseID == "" {
			return noop, nil
		}
		return noop, openAIAgentRecoveryRefusal(ctx, "body_unreadable")
	}
	if !utf8.Valid(body) || !openAIEncryptedJSONUnambiguous(body) {
		if !request.preservesHistory() && len(request.items) == 0 && request.owner == nil && request.previousResponseID == "" {
			return noop, nil
		}
		return noop, openAIAgentRecoveryRefusal(ctx, "body_unreadable")
	}
	if request.metadataAccountID != 0 && (!account.IsOpenAIOAuth() || request.metadataAccountID != account.ID || !request.oauthReplayPrepared || request.httpProjection == nil) {
		return noop, request.dispatch.refuse()
	}
	if request.dispatch != nil && !request.dispatch.intact(body) {
		if request.protectsDispatch() {
			return noop, request.dispatch.refuse()
		}
		request.dispatch.record("observed_change")
	}
	expectedInput, expectedControls := request.inputDigest, request.replayControlsDigest
	expectedFingerprints, fingerprintSource := request.controlFingerprints, "original_replay"
	if request.nativeReplayPrepared && !request.omittedHistory {
		if request.nativeAccountID != account.ID {
			return noop, openAIAgentRecoveryRefusal(ctx, "route_identity")
		}
		expectedInput = request.nativeInputDigest
	}
	if request.projectedControls() && account.IsOpenAIApiKey() && request.apiReplayPrepared {
		expectedInput, expectedControls = request.apiInputDigest, request.apiControlsDigest
		expectedFingerprints, fingerprintSource = request.apiFingerprints, "api_key_replay"
	}
	if request.projectedControls() && account.UsesOpenAICodexProtocol() {
		if !request.oauthReplayPrepared {
			return noop, openAIAgentRecoveryError("wire_changed")
		}
		expectedInput, expectedControls = request.oauthInputDigest, request.oauthControlsDigest
		expectedFingerprints, fingerprintSource = request.oauthFingerprints, "oauth_replay"
	}
	if request.preservesHistory() && openAIAgentRecoveryInputDigest(body) != expectedInput {
		if request.omittedHistory {
			logger.FromContext(ctx).Warn("openai.encrypted_history_409_refused", zap.String("stage", "input_integrity"))
		}
		return noop, openAIAgentRecoveryRefusal(ctx, "input_integrity")
	}
	if request.projectedControls() {
		previousResponsePresent := gjson.GetBytes(body, "previous_response_id").Exists()
		conversationPresent := gjson.GetBytes(body, "conversation").Exists()
		controlsDigestChanged := openAI409ControlsDigest(body) != expectedControls
		if previousResponsePresent || conversationPresent || controlsDigestChanged {
			report := openAI409ControlDiagnostic(body, expectedFingerprints, fingerprintSource, controlsDigestChanged, previousResponsePresent, conversationPresent)
			return noop, openAIRecoveryControlsWireRefusal(ctx, report)
		}
	}
	if request.previousResponseID != "" && parseRawJSONView(body).Get("previous_response_id").String() != request.previousResponseID {
		return noop, openAIAgentRecoveryError("owner_unavailable")
	}
	items := openAIAgentRecoveryItemDigests(body)
	if len(items) != len(request.items) {
		if request.owner != nil || request.preservesHistory() {
			return noop, openAIAgentRecoveryError("wire_changed")
		}
		return noop, nil
	}
	for i := range items {
		if items[i] != request.items[i] {
			if request.owner != nil || request.preservesHistory() {
				return noop, openAIAgentRecoveryError("wire_changed")
			}
			return noop, nil
		}
	}
	wire := openAIAgentRecoveryWireDigest(req.URL.String(), req.Header, parseRawJSONView(body).Get("model").String())
	binding := openAIAgentRecoveryBinding{accountID: account.ID, config: openAIAgentRecoveryConfig(account, request.model), wire: wire, expiresAt: time.Now().Add(s.openAIWSSessionStickyTTL())}
	if request.owner != nil && !sameOpenAIAgentRecoveryRoute(*request.owner, binding) &&
		(!request.canSwitchAccount() || (request.owner.accountID == binding.accountID && request.owner.config == binding.config)) {
		return noop, &openAIAgentUnsentWireError{error: openAIAgentRecoveryError("wire_changed")}
	}
	if request.omitted400History && (request.retry400Route == nil || !sameOpenAIAgentRecoveryRoute(*request.retry400Route, binding)) {
		return noop, openAIAgentRecoveryError("wire_changed")
	}
	if request.ownerBindingRequired() && !sameOpenAIAgentRecoveryRoute(*request.owner, binding) {
		return noop, openAIAgentRecoveryRefusal(ctx, "route_identity")
	}
	if err := s.checkOpenAIAgentRecoveryRecords(ctx, request, binding); err != nil {
		return noop, err
	}
	if request.dispatchParent != nil {
		if err := s.checkOpenAIAgentRecoveryRecords(ctx, request.dispatchParent, binding); err != nil {
			return noop, err
		}
	}
	// A text projection contains client-reported tool data. It must not
	// become a new readable shadow under an opaque response.
	if !request.hasRepairReceipts() && !request.reportedDispatchTools() {
		s.prepareOpenAIReadableShadow(ctx, request, body)
	}
	delivery := newOpenAIAgentRecoveryDelivery(s, ctx, request, binding)
	if request.httpRepair != nil {
		if err := s.claimHTTPRepair(ctx, request, account, body); err != nil {
			return noop, err
		}
	}
	if _, ok := ctx.Value(openAIHTTPContinuityKey{}).(openAIHTTPContinuity); ok && gjson.GetBytes(body, "store").Type == gjson.False {
		if id, allowed := s.httpContinuityRoute(account, request.model); allowed {
			delivery.httpNative, delivery.httpDesktopID = id == 0, id
		}
	}
	request.delivery = delivery
	if request.protectsDispatch() {
		if request.metadataAccountID != 0 {
			request.dispatch.record("metadata_admitted")
		}
		request.dispatch.record("admitted_intact")
	}
	return func(completed bool) {
		delivery.finish(completed && ctx.Err() == nil)
		if !completed || ctx.Err() != nil || request.omitted400History {
			return
		}
		ttl := s.openAIWSSessionStickyTTL()
		if proofTTL := delivery.proofTTL(); proofTTL > ttl {
			ttl = proofTTL
		}
		binding.expiresAt = time.Now().Add(ttl)
		s.publishOpenAIAgentRecoveryInputs(ctx, request, binding)
	}, nil
}

func (s *OpenAIGatewayService) checkOpenAIAgentRecoveryRecords(ctx context.Context, request *openAIAgentRecoveryRequest, binding openAIAgentRecoveryBinding) error {
	observed := *request
	observed.diagnostics.owners = openAIRecoveryOwnerCounts{observed: true, total: len(request.keys), unexamined: len(request.keys)}
	request = &observed // Actual-send counts must not mutate the original proof.
	shared, _ := s.cache.(OpenAIAgentRecoveryCache)
	if shared != nil {
		storeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		for _, key := range request.keys {
			raw, err := shared.GetOpenAIAgentRecovery(storeCtx, hex.EncodeToString(key[:]))
			if err != nil {
				return openAIRecoveryDiagnosticError("store_unavailable", "owner_lookup_unavailable", request)
			}
			old, found, err := decodeOpenAIAgentRecoveryBinding(raw)
			if err != nil {
				return openAIRecoveryDiagnosticError("store_unavailable", "owner_lookup_unavailable", request)
			}
			request.diagnostics.owners.observe(old, found, nil)
			if !request.completedOwnerUnchanged(key, old, found) {
				return openAIRecoveryDiagnosticError("owner_conflict", openAIRecoveryOwnerDetail(old, found), request)
			}
			if found && (old.conflicted || old.failed || old.pending != "" || (!request.disableOwnerBinding && !sameOpenAIAgentRecoveryRoute(old, binding))) {
				return openAIRecoveryDiagnosticError("owner_conflict", openAIRecoveryOwnerDetail(old, found), request)
			}
			if !found && request.known[key] {
				return openAIRecoveryDiagnosticError("owner_unavailable", "owner_delivery_unknown", request)
			}
		}
	} else {
		state := &s.agentMessageRecovery
		state.mu.Lock()
		defer state.mu.Unlock()
		for _, key := range request.keys {
			old, exists := state.bindings[key]
			found := exists && time.Now().Before(old.expiresAt)
			request.diagnostics.owners.observe(old, found, nil)
			if !request.completedOwnerUnchanged(key, old, found) {
				return openAIRecoveryDiagnosticError("owner_conflict", openAIRecoveryOwnerDetail(old, found), request)
			}
			if found && (old.conflicted || old.failed || old.pending != "" || (!request.disableOwnerBinding && !sameOpenAIAgentRecoveryRoute(old, binding))) {
				return openAIRecoveryDiagnosticError("owner_conflict", openAIRecoveryOwnerDetail(old, found), request)
			}
			if !found && request.known[key] {
				return openAIRecoveryDiagnosticError("owner_unavailable", "owner_delivery_unknown", request)
			}
		}
	}
	return nil
}

func (s *OpenAIGatewayService) publishOpenAIAgentRecoveryInputs(ctx context.Context, request *openAIAgentRecoveryRequest, binding openAIAgentRecoveryBinding) {
	consumed := request.consumedDispatchKeys()
	keys := make([][32]byte, 0, len(consumed))
	for _, key := range consumed {
		if !request.canSwitchAccount() || !request.known[key] {
			keys = append(keys, key)
		}
	}
	shared, _ := s.cache.(OpenAIAgentRecoveryCache)
	if shared != nil {
		storeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		for _, key := range keys {
			// After delivery a failed publication cannot be undone. It loses
			// future availability; it never authorizes an unproven owner.
			if err := shared.PublishOpenAIAgentRecovery(storeCtx, hex.EncodeToString(key[:]), encodeOpenAIAgentRecoveryBinding(binding), time.Until(binding.expiresAt)); err != nil {
				logger.L().Warn("openai.agent_recovery_publish_failed", zap.Int64("account_id", binding.accountID), zap.Error(err))
				break
			}
		}
		return
	}
	state := &s.agentMessageRecovery
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.bindings == nil {
		state.bindings = make(map[[32]byte]openAIAgentRecoveryBinding)
	}
	if len(state.bindings) >= openAIAgentRecoveryMaxEntries {
		for key, value := range state.bindings {
			if !time.Now().Before(value.expiresAt) {
				delete(state.bindings, key)
			}
		}
	}
	for _, key := range keys {
		old, exists := state.bindings[key]
		if exists && time.Now().Before(old.expiresAt) && (old.conflicted || old.failed || old.pending != "" || !sameOpenAIAgentRecoveryRoute(old, binding)) {
			old.conflicted = true
			state.bindings[key] = old
			continue
		}
		if !exists && len(state.bindings) >= openAIAgentRecoveryMaxEntries {
			// Saturation loses recovery availability, never task contents.
			continue
		}
		retained := binding
		if exists && old.expiresAt.After(retained.expiresAt) {
			retained.expiresAt = old.expiresAt
		}
		state.bindings[key] = retained
	}
}

func (r *openAIAgentRecoveryRequest) itemKey(item [32]byte) [32]byte {
	scope, _ := json.Marshal([]string{strconv.FormatInt(r.keyID, 10), strconv.FormatInt(r.groupID, 10), r.session, r.model, hex.EncodeToString(item[:])})
	return sha256.Sum256(scope)
}

const (
	openAIUnambiguousUnknown uint8 = iota
	openAIUnambiguousValid
	openAIUnambiguousInvalid
)

// Capture only hashes from the final client representation, after terminal
// output reconstruction and tool/name restoration. The attempt's completion
// callback decides whether delivery succeeded; item.done alone grants nothing.
func observeOpenAIAgentRecoveryOutput(c *gin.Context, body []byte, nested bool) error {
	return observeOpenAIAgentRecoveryOutputWithState(c, body, nested, openAIUnambiguousUnknown)
}

func observeOpenAIAgentRecoveryOutputWithState(c *gin.Context, body []byte, nested bool, unambiguousState uint8) error {
	request := openAIAgentRecoveryFromContext(c.Request.Context())
	if request == nil || request.delivery == nil {
		return nil
	}
	if unambiguousState == openAIUnambiguousInvalid {
		return nil
	}
	if nested && unambiguousState == openAIUnambiguousUnknown {
		// Fast exit on delta/keepalive SSE frames that carry neither "response"
		// nor "item": all recovery/shadow/tool observers are guaranteed no-ops.
		var hasResponse, hasItem bool
		if !jsonfast.ScanObjectFields(body, func(key, quoted []byte, needsDecode bool, _, _ int) bool {
			if !hasResponse && jsonfast.KeyEquals(key, quoted, needsDecode, "response") {
				hasResponse = true
			} else if !hasItem && jsonfast.KeyEquals(key, quoted, needsDecode, "item") {
				hasItem = true
			}
			return !(hasResponse && hasItem)
		}) {
			return nil
		}
		if !hasResponse && !hasItem {
			return nil
		}
	}
	if unambiguousState == openAIUnambiguousUnknown {
		if !utf8.Valid(body) || !openAIEncryptedJSONUnambiguous(body) {
			return nil
		}
	}
	view := parseRawJSONView(body)
	var outputRes, itemRes gjson.Result
	if nested {
		outputRes = view.Get("response.output")
		itemRes = view.Get("item")
	} else {
		outputRes = view.Get("output")
	}
	completed := openAIAgentCompletedResponseFromView(view, nested)
	outputSafeComputed := false
	outputSafe := true
	checkOutputSafe := func() bool {
		if !outputSafeComputed {
			outputSafe = openAIReadableShadowOutputSafeResult(outputRes)
			outputSafeComputed = true
		}
		return outputSafe
	}
	if request.shadowCandidate != nil || request.shadowEligible {
		request.shadowUnsafeOutput = request.shadowUnsafeOutput || !checkOutputSafe()
		if nested && itemRes.IsObject() {
			kind := itemRes.Get("type").String()
			request.shadowUnsafeOutput = request.shadowUnsafeOutput || (kind != "agent_message" && kind != "message" && kind != "reasoning")
		}
	}
	request.delivery.observeToolsValidated(view, outputRes, itemRes, nested, completed)
	var outputDigests [][32]byte
	var items [][32]byte
	if bytes.Contains(body, []byte("agent_message")) || jsonfast.HasASCIIIdentUnicodeEscape(body) {
		outputDigests = openAIAgentRecoveryDigestsFromResult(outputRes)
		items = outputDigests
		// Even an early item/response event can already contain the entire opaque
		// item. Fence it before any bytes are released, without granting success.
		if nested && itemRes.Exists() {
			if itemDigests := openAIAgentRecoveryDigestsFromResult(itemRes); len(itemDigests) > 0 {
				if len(items) == 0 {
					items = itemDigests
				} else {
					combined := make([][32]byte, 0, len(items)+len(itemDigests))
					combined = append(combined, items...)
					combined = append(combined, itemDigests...)
					items = combined
				}
			}
		}
	}
	if completed {
		request.outputs = outputDigests
		request.shadowOutputSafe = !request.shadowUnsafeOutput && checkOutputSafe()
	}
	return request.delivery.reserve(items)
}

// This does not deduplicate client requests or external tools. It only prevents
// the handler from automatically replaying an ambiguous result submission on a
// proven native task route, including pool-mode same-account retry.
func OpenAIAgentToolResultContinuation(ctx context.Context) bool {
	r := openAIAgentRecoveryFromContext(ctx)
	return r != nil && (r.owner != nil || r.preservesHistory()) && r.toolResult
}

// Readable recovery prohibits ambiguous replays and input-rewriting retries.
// A proven native HTTP quota refusal may use the existing next-account budget.
func OpenAIAgentOmittedHistory(ctx context.Context) bool {
	r := openAIAgentRecoveryFromContext(ctx)
	return r != nil && r.omittedHistory
}

func OpenAIAgentRecoveryNoReplay(ctx context.Context) bool {
	return openAIAgentRecoveryFromContext(ctx).protectsDispatch() || OpenAIAgentToolResultContinuation(ctx) || OpenAIAgentOmittedHistory(ctx)
}

func (r *openAIAgentRecoveryRequest) portableDispatch() bool {
	return r.protectsDispatch() && r.omittedHistory && r.omittedSource.protectsDispatch() &&
		!r.dispatch.encrypted && r.owner == nil && len(r.items) == 0 && !r.hasRepairReceipts()
}

func (r *openAIAgentRecoveryRequest) reportedDispatchTools() bool {
	return r.portableDispatch() && r.omittedSource.toolProofStatus == openAIToolProofMissing
}

func OpenAIAgentToolResultCanFailover(ctx context.Context, failure *UpstreamFailoverError) bool {
	if r := openAIAgentRecoveryFromContext(ctx); r != nil && (r.httpRepair != nil || (r.protectsDispatch() && !r.portableDispatch())) {
		return false
	}
	if OpenAIAgentOmittedHistory(ctx) {
		return ctx.Err() == nil && failure != nil && failure.recoveryQuotaRejected && failure.IsAccountQuotaExhausted()
	}
	if !OpenAIAgentToolResultContinuation(ctx) {
		return true
	}
	r := openAIAgentRecoveryFromContext(ctx)
	return !r.omittedHistory && r.canSwitchAccount() && failure != nil && failure.RequestRejected
}

// Called only after the real native HTTP transport returned a refusal. Neither
// a stream error nor a WS fallback can mint permission to replay readable work.
func openAI409QuotaFailoverSafe(ctx context.Context, c *gin.Context, failure *UpstreamFailoverError, attempts int, transport OpenAIUpstreamTransport) bool {
	r := openAIAgentRecoveryFromContext(ctx)
	if r == nil || (!r.omittedHistory && !(r.protectsDispatch() && r.ownerBindingRequired())) ||
		r.httpRepair != nil || r.omitted400History || r.disallowLearning || ctx.Err() != nil ||
		attempts != 1 || transport != OpenAIUpstreamTransportHTTPSSE || failure == nil || !failure.RequestRejected ||
		!failure.IsAccountQuotaExhausted() || openAIStreamClientOutputStarted(c, false) || OpenAIHeaderWaitDisconnected(c) {
		return false
	}
	d := r.delivery
	if r.protectsDispatch() && !r.portableDispatch() && (d == nil || !r.ownerBindingRequired() || d.binding.accountID != r.owner.accountID) {
		return false
	}
	// shadowCandidate is prepared before dispatch; only observed output or
	// delivery publication prevents retrying an explicit quota refusal.
	return d != nil && len(r.outputs) == 0 && !r.shadowOutputSafe && !r.shadowUnsafeOutput &&
		len(d.keys) == 0 && len(d.epochs) == 0 && len(d.tools) == 0 && !d.toolTerminal && !d.toolInvalid
}

// Native remote compaction v2 consumes an already proven task but proves no new
// route, so it is never published. It must reach the recorded owner with the
// same account configuration, URL, identity headers, model and intact opaque
// items. The only tolerated wire difference is the remote_compaction_v2
// negotiation token that the gateway adds to every v2 compaction turn (API key
// routes do not advertise it on ordinary turns).
func (s *OpenAIGatewayService) checkOpenAIAgentRecoveryCompaction(ctx context.Context, account *Account, req *http.Request) error {
	request := openAIAgentRecoveryFromContext(ctx)
	if request == nil || (request.owner == nil && !request.preservesHistory() && request.previousResponseID == "") {
		return nil
	}
	if err := s.checkOpenAIAgentRecoveryAccount(ctx, account); err != nil {
		return err
	}
	if !account.IsOpenAI() || account.HasManagedOpenAIConnections() || account.AuthConnectionID != "" ||
		account.IsOpenAIPassthroughEnabled() || account.IsCopilotSDKEnabled() || account.IsSIWCEnabled() ||
		req == nil || req.URL == nil || req.GetBody == nil {
		return openAIAgentRecoveryError("wire_changed")
	}
	reader, err := req.GetBody()
	if err != nil {
		return openAIAgentRecoveryError("wire_changed")
	}
	body, err := io.ReadAll(reader)
	_ = reader.Close()
	if err != nil || !utf8.Valid(body) || !openAIEncryptedJSONUnambiguous(body) {
		return openAIAgentRecoveryError("wire_changed")
	}
	if request.preservesHistory() && openAIAgentRecoveryInputDigest(body) != request.inputDigest {
		return openAIAgentRecoveryError("wire_changed")
	}
	if request.previousResponseID != "" && parseRawJSONView(body).Get("previous_response_id").String() != request.previousResponseID {
		return openAIAgentRecoveryError("owner_unavailable")
	}
	items := openAIAgentRecoveryItemDigests(body)
	if len(items) != len(request.items) {
		return openAIAgentRecoveryError("wire_changed")
	}
	for i := range items {
		if items[i] != request.items[i] {
			return openAIAgentRecoveryError("wire_changed")
		}
	}
	if request.disableOwnerBinding {
		return s.checkOpenAIAgentRecoveryRecords(ctx, request, openAIAgentRecoveryBinding{})
	}
	model := parseRawJSONView(body).Get("model").String()
	url := req.URL.String()
	if openAIAgentRecoveryWireDigest(url, req.Header, model) == request.owner.wire ||
		openAIAgentRecoveryWireDigest(url, withoutOpenAIRemoteCompactionV2Feature(req.Header), model) == request.owner.wire {
		return nil
	}
	return openAIAgentRecoveryError("wire_changed")
}

func openAIAgentRecoveryWireDigest(url string, header http.Header, model string) [32]byte {
	wire, _ := json.Marshal([]any{url, openAIAgentRecoveryWireHeaders(header), model})
	return sha256.Sum256(wire)
}

// withoutOpenAIRemoteCompactionV2Feature removes only the compaction
// negotiation token; every other beta feature and header stays significant.
func withoutOpenAIRemoteCompactionV2Feature(header http.Header) http.Header {
	stripped := header.Clone()
	for key, values := range stripped {
		if !strings.EqualFold(key, "x-codex-beta-features") {
			continue
		}
		kept := make([]string, 0, len(values))
		for _, value := range values {
			tokens := make([]string, 0, 2)
			for _, token := range strings.Split(value, ",") {
				if token = strings.TrimSpace(token); token != "" && token != openAIRemoteCompactionV2Feature {
					tokens = append(tokens, token)
				}
			}
			if len(tokens) > 0 {
				kept = append(kept, strings.Join(tokens, ","))
			}
		}
		if len(kept) == 0 {
			delete(stripped, key)
		} else {
			stripped[key] = kept
		}
	}
	return stripped
}

// Header overrides may retain wire casing rather than net/http's canonical
// spelling. Header.Get/Values would miss those actual outbound identity fields.
// Include every spelling/value deterministically, including duplicate variants.
func openAIAgentRecoveryWireHeaders(header http.Header) []any {
	var keys []string
	for key := range header {
		switch strings.ToLower(key) {
		case "authorization", "chatgpt-account-id", "openai-organization", "openai-project", "openai-beta", "x-codex-beta-features", strings.ToLower(responsesLiteHeader):
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	values := make([]any, 0, len(keys))
	for _, key := range keys {
		values = append(values, []any{key, header[key]})
	}
	return values
}
