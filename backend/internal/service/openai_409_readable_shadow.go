package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/pkg/jsonfast"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// Bounded, optional shared data plane. There is deliberately no local fallback.
// The principal budget spans all groups, models, sessions and task identities.
const (
	OpenAIReadableShadowMaxBytes   = 64 * 1024
	OpenAIReadableShadowMaxRecords = 8
	OpenAIReadableShadowTTL        = 30 * time.Minute
)

type OpenAIReadableShadowCache interface {
	GetOpenAIReadableShadow(ctx context.Context, principal, task string) (string, error)
	PutOpenAIReadableShadow(ctx context.Context, principal, task, value string, ttl time.Duration) error
	InvalidateOpenAIReadableShadow(ctx context.Context, principal, task string) error
}

type openAIReadableShadowContextKey struct{}

type openAIReadableShadowObservation struct {
	principal string
	task      string
	raw       string
	epoch     string
	fences    map[string]string
}

// This is observed readable context, not provider state or a generation to
// replay. Fences include the specific delivered output and all known sources.
type openAIReadableShadow struct {
	Version      int               `json:"version"`
	Scope        string            `json:"scope"`
	Input        json.RawMessage   `json:"input"`
	Instructions json.RawMessage   `json:"instructions,omitempty"`
	Fences       map[string]string `json:"fences"`
	Epoch        string            `json:"epoch"`
}

func (r *openAIAgentRecoveryRequest) shadowPrincipal() string {
	encoded, _ := json.Marshal([]any{1, r.userID, r.keyID})
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])
}

func (r *openAIAgentRecoveryRequest) shadowTaskKey(item [32]byte) string {
	encoded, _ := json.Marshal([]any{1, r.shadowPrincipal(), r.groupID, r.shadowModel, r.session, hex.EncodeToString(item[:])})
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])
}

func (r *openAIAgentRecoveryRequest) shadowEpochKey(item [32]byte) string {
	return r.shadowPrincipal() + ":" + r.shadowTaskKey(item)
}

// Restore before moderation, image/long-context admission and token reservation.
// The first supported future case is one exact opaque agent task with no new
// client intent or unpaired tool work. Existing readable requests never consult
// shadow. A miss/error leaves ordinary routing/refusal intact, never invents text.
func (s *OpenAIGatewayService) RestoreOpenAIReadableShadow(ctx context.Context, c *gin.Context, body []byte, session string) (restoredCtx context.Context, restoredBody []byte) {
	state := openAIRecoveryShadowState{lookup: "not_consulted", epoch: "not_checked"}
	defer func() { restoredCtx = context.WithValue(restoredCtx, openAIRecoveryShadowStateKey{}, state) }()
	if s == nil || s.settingService == nil ||
		(!bytes.Contains(body, []byte("agent_message")) && !jsonfast.HasASCIIIdentUnicodeEscape(body)) ||
		isOpenAIResponsesCompactPath(c) || isOpenAINativeCompactionV2(c) ||
		openAI409HasReadableIntent(body) ||
		!utf8.Valid(body) || !openAIEncryptedJSONUnambiguous(body) {
		return ctx, body
	}
	if s.protectsAgentDispatch(c, body) {
		return ctx, body
	}
	items := openAIAgentRecoveryItemDigests(body)
	root := parseRawJSONView(body)
	inputView := root.Get("input")
	if len(items) != 1 || !inputView.IsArray() {
		return ctx, body
	}
	inputItems := inputView.Array()
	if len(inputItems) != 1 {
		return ctx, body
	}
	for _, item := range inputItems {
		if item.Get("type").String() != "agent_message" {
			// A media/opaque user request or new tool result can be a distinct
			// task. Never replace that unknown intent with an older objective.
			return ctx, body
		}
	}
	keyID := getAPIKeyIDFromContext(c)
	r := &openAIAgentRecoveryRequest{keyID: keyID, userID: openAIReadableRecoveryUser(c, keyID),
		groupID: getOpenAIGroupIDFromContext(c), session: session, shadowModel: root.Get("model").String()}
	store, ok := s.cache.(OpenAIReadableShadowCache)
	if !ok || r.userID <= 0 || r.keyID <= 0 || r.session == "" || r.shadowModel == "" ||
		!s.settingService.IsOpenAI409OmitEncryptedHistoryEnabledCached(ctx) {
		return ctx, body
	}
	storeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	task := r.shadowTaskKey(items[0])
	epochs, ok := s.cache.(OpenAIAgentRecoveryEpochCache)
	if !ok {
		return ctx, body
	}
	var epoch string
	state.lookup, state.epoch = "miss", "unknown"
	for {
		var err error
		epoch, err = epochs.GetOpenAIAgentRecoveryEpoch(storeCtx, r.shadowPrincipal()+":"+task)
		if err != nil {
			state.lookup = "unavailable"
			return ctx, body
		}
		if !strings.HasPrefix(epoch, "pending:") {
			break
		}
		state.epoch = "pending"
		timer := time.NewTimer(5 * time.Millisecond)
		select {
		case <-storeCtx.Done():
			timer.Stop()
			return ctx, body
		case <-timer.C:
		}
	}
	if !strings.HasPrefix(epoch, "ready:pending:") {
		state.epoch = "not_ready"
		if epoch == "" {
			state.epoch = "missing"
		}
		if strings.HasPrefix(epoch, "pending:") {
			state.epoch = "pending"
		}
		return ctx, body
	}
	state.epoch = "ready"
	raw, err := store.GetOpenAIReadableShadow(storeCtx, r.shadowPrincipal(), task)
	if err != nil || raw == "" || len(raw) > OpenAIReadableShadowMaxBytes {
		if err != nil {
			state.lookup = "unavailable"
		}
		if len(raw) > OpenAIReadableShadowMaxBytes {
			state.lookup = "invalid"
		}
		return ctx, body
	}
	state.lookup = "invalid"
	var record openAIReadableShadow
	if json.Unmarshal([]byte(raw), &record) != nil || record.Version != 2 || record.Scope != task || epoch != "ready:"+record.Epoch ||
		len(record.Fences) == 0 || len(record.Fences) > 64 || !gjson.ParseBytes(record.Input).IsArray() ||
		s.checkOpenAIReadableShadowFences(storeCtx, record.Fences) != nil {
		return ctx, body
	}
	// Keep the supplied opaque item until the existing lossy builder detaches
	// it. Its original owner is still re-read at selection and the final send.
	var restored []json.RawMessage
	if json.Unmarshal(record.Input, &restored) != nil {
		return ctx, body
	}
	for _, item := range gjson.GetBytes(body, "input").Array() {
		restored = append(restored, json.RawMessage(item.Raw))
	}
	input, err := json.Marshal(restored)
	if err != nil {
		return ctx, body
	}
	clean, err := sjson.SetRawBytes(body, "input", input)
	if err == nil && len(record.Instructions) > 0 {
		clean, err = sjson.SetRawBytes(clean, "instructions", record.Instructions)
	}
	if err != nil || !openAI409HasReadableIntent(clean) {
		return ctx, body
	}
	observation := &openAIReadableShadowObservation{principal: r.shadowPrincipal(), task: task, raw: raw, epoch: epoch, fences: record.Fences}
	if s.checkOpenAIReadableShadowObservation(storeCtx, observation) != nil {
		state.lookup, state.epoch = "changed", "unknown"
		return ctx, body
	}
	state.lookup = "hit"
	return context.WithValue(WithRecoveredContextPrivacy(ctx), openAIReadableShadowContextKey{}, observation), clean
}

func (s *OpenAIGatewayService) checkOpenAIReadableShadowObservation(ctx context.Context, observation *openAIReadableShadowObservation) error {
	if observation == nil {
		return nil
	}
	store, ok := s.cache.(OpenAIReadableShadowCache)
	epochs, hasEpoch := s.cache.(OpenAIAgentRecoveryEpochCache)
	if !ok || !hasEpoch {
		return openAIRecoveryDiagnosticError("store_unavailable", "shadow_store_unavailable", nil)
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	raw, err := store.GetOpenAIReadableShadow(ctx, observation.principal, observation.task)
	if err != nil {
		return openAIRecoveryDiagnosticError("store_unavailable", "shadow_store_unavailable", nil)
	}
	epoch, err := epochs.GetOpenAIAgentRecoveryEpoch(ctx, observation.principal+":"+observation.task)
	if err != nil {
		return openAIRecoveryDiagnosticError("store_unavailable", "shadow_store_unavailable", nil)
	}
	if epoch != observation.epoch {
		return openAIRecoveryDiagnosticError("owner_conflict", "shadow_epoch_changed", &openAIAgentRecoveryRequest{diagnostics: openAIRecoveryDiagnostics{shadow: openAIRecoveryShadowState{lookup: "hit", epoch: "changed"}}})
	}
	if raw != observation.raw {
		return openAIRecoveryDiagnosticError("owner_conflict", "shadow_record_changed", &openAIAgentRecoveryRequest{diagnostics: openAIRecoveryDiagnostics{shadow: openAIRecoveryShadowState{lookup: "changed", epoch: "ready"}}})
	}
	return s.checkOpenAIReadableShadowFences(ctx, observation.fences)
}

func (s *OpenAIGatewayService) checkOpenAIReadableShadowFences(ctx context.Context, fences map[string]string) error {
	if len(fences) == 0 {
		return nil
	}
	store, ok := s.cache.(OpenAIAgentRecoveryCache)
	if !ok {
		return openAIRecoveryDiagnosticError("store_unavailable", "shadow_store_unavailable", nil)
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	for key, expected := range fences {
		binding, found, err := decodeOpenAIAgentRecoveryBinding(expected)
		if err != nil || !found || binding.pending != "" || binding.failed || binding.conflicted {
			return openAIRecoveryDiagnosticError("owner_conflict", "shadow_fence_invalid", nil)
		}
		actual, err := store.GetOpenAIAgentRecovery(ctx, key)
		if err != nil {
			return openAIRecoveryDiagnosticError("store_unavailable", "shadow_store_unavailable", nil)
		}
		if actual != expected {
			return openAIRecoveryDiagnosticError("owner_conflict", "shadow_fence_changed", nil)
		}
	}
	return nil
}

var (
	openAIJSONUnicodeEscapeBytes = []byte(`\u`)
	openAIJSONSlashEscapeBytes   = []byte(`\/`)
)

// openAIJSONStringMinCompactBytes returns a strict mathematical lower bound on
// the byte length of raw (a JSON string literal including quotes) after
// json.Unmarshal + json.Marshal. Only \uXXXX (at most 6:1) and \/ (2:1) can
// shrink under Go's json.Marshal; ordinary escapes (\n, \t, \", \\) cannot.
func openAIJSONStringMinCompactBytes(raw []byte) int {
	if len(raw) <= 2 {
		return len(raw)
	}
	if bytes.Contains(raw, openAIJSONUnicodeEscapeBytes) {
		return 2 + (len(raw)-2)/6
	}
	if bytes.Contains(raw, openAIJSONSlashEscapeBytes) {
		return 2 + (len(raw)-2)/2
	}
	return len(raw)
}

// openAIJSONValueMinCompactBytes returns a strict mathematical lower bound on
// the compact marshaled size of a JSON value (e.g. an array or object), capped
// early once the lower bound exceeds limit.
func openAIJSONValueMinCompactBytes(raw []byte, limit int) int {
	if len(raw) == 0 {
		return 0
	}
	divisor := 1
	if bytes.Contains(raw, openAIJSONUnicodeEscapeBytes) {
		divisor = 6
	} else if bytes.Contains(raw, openAIJSONSlashEscapeBytes) {
		divisor = 2
	}
	hasWS := bytes.IndexByte(raw, ' ') >= 0 ||
		bytes.IndexByte(raw, '\n') >= 0 ||
		bytes.IndexByte(raw, '\t') >= 0 ||
		bytes.IndexByte(raw, '\r') >= 0
	if !hasWS {
		return len(raw) / divisor
	}
	stopAt := (limit + 1) * divisor
	nonWS := 0
	for _, b := range raw {
		if b != ' ' && b != '\t' && b != '\n' && b != '\r' {
			nonWS++
			if nonWS >= stopAt {
				break
			}
		}
	}
	return nonWS / divisor
}

// openAIReadableShadowFastEligible performs a single zero-allocation precheck
// to reject requests that can never fit within OpenAIReadableShadowMaxBytes or
// contain unsupported item types/roles/parts, avoiding multi-MB decode/marshal
// churn on ordinary large requests.
//
// Any malformed JSON or ambiguous escape falls through (returns true) so the
// full validator keeps exact error/refusal semantics.
func openAIReadableShadowFastEligible(body []byte) bool {
	if len(body) == 0 {
		return false
	}
	eligible := true
	minBytes := 0
	seenInput := false
	seenInstructions := false

	ok := jsonfast.StreamObjectFields(body, func(key, quoted []byte, needsDecode bool, valStart int) (int, bool) {
		if !seenInstructions && jsonfast.KeyEquals(key, quoted, needsDecode, "instructions") {
			seenInstructions = true
			valEnd, vOK := jsonfast.SkipValueAt(body, valStart)
			if !vOK {
				return 0, false
			}
			instructionsRaw := body[valStart:valEnd]
			if len(instructionsRaw) > 0 && !bytes.Equal(instructionsRaw, []byte("null")) {
				if instructionsRaw[0] != '"' {
					eligible = false
					return 0, false
				}
				minBytes += openAIJSONStringMinCompactBytes(instructionsRaw)
				if minBytes > OpenAIReadableShadowMaxBytes {
					eligible = false
					return 0, false
				}
			}
			return valEnd, !(seenInput && seenInstructions)
		}

		if !seenInput && jsonfast.KeyEquals(key, quoted, needsDecode, "input") {
			seenInput = true
			if valStart >= len(body) {
				return 0, false
			}
			switch body[valStart] {
			case '"':
				valEnd, vOK := jsonfast.SkipValueAt(body, valStart)
				if !vOK {
					return 0, false
				}
				minBytes += openAIJSONStringMinCompactBytes(body[valStart:valEnd])
				if minBytes > OpenAIReadableShadowMaxBytes {
					eligible = false
					return 0, false
				}
				return valEnd, !(seenInput && seenInstructions)
			case '[':
				// Stream each array element and bail out the instant minBytes > 64 KB
				// or an unsupported item shape is encountered, without scanning the
				// remainder of a multi-MB input array.
				endPos, arrOK := jsonfast.ForEachArrayItemFrom(body, valStart, func(start, end int) bool {
					item := body[start:end]
					if len(item) == 0 || item[0] != '{' {
						eligible = false
						return false
					}
					var typeRaw, roleRaw, contentRaw, outputRaw, argsRaw, statusRaw, callIDRaw []byte
					var hasType, hasRole, hasContent, hasOutput, hasArgs, hasStatus, hasCallID bool
					if !jsonfast.ScanObjectFields(item, func(k, q []byte, nd bool, s, e int) bool {
						switch {
						case !hasType && jsonfast.KeyEquals(k, q, nd, "type"):
							typeRaw, hasType = item[s:e], true
						case !hasRole && jsonfast.KeyEquals(k, q, nd, "role"):
							roleRaw, hasRole = item[s:e], true
						case !hasContent && jsonfast.KeyEquals(k, q, nd, "content"):
							contentRaw, hasContent = item[s:e], true
						case !hasOutput && jsonfast.KeyEquals(k, q, nd, "output"):
							outputRaw, hasOutput = item[s:e], true
						case !hasArgs && jsonfast.KeyEquals(k, q, nd, "arguments"):
							argsRaw, hasArgs = item[s:e], true
						case !hasStatus && jsonfast.KeyEquals(k, q, nd, "status"):
							statusRaw, hasStatus = item[s:e], true
						case !hasCallID && jsonfast.KeyEquals(k, q, nd, "call_id"):
							callIDRaw, hasCallID = item[s:e], true
						}
						return true
					}) {
						// Malformed item: fall back to full validator.
						return false
					}

					kindIsEmptyOrMsg := !hasType || bytes.Equal(typeRaw, []byte("null")) ||
						jsonfast.StringValueEquals(typeRaw, "") || jsonfast.StringValueEquals(typeRaw, "message")
					remaining := OpenAIReadableShadowMaxBytes - minBytes
					switch {
					case kindIsEmptyOrMsg:
						if !hasRole || !(jsonfast.StringValueEquals(roleRaw, "user") ||
							jsonfast.StringValueEquals(roleRaw, "assistant") ||
							jsonfast.StringValueEquals(roleRaw, "system") ||
							jsonfast.StringValueEquals(roleRaw, "developer")) {
							eligible = false
							return false
						}
						if hasContent && len(contentRaw) > 0 && !bytes.Equal(contentRaw, []byte("null")) {
							if contentRaw[0] == '"' {
								minBytes += openAIJSONStringMinCompactBytes(contentRaw)
							} else if contentRaw[0] == '[' {
								if !bytes.Contains(contentRaw, []byte("encrypted_content")) && !jsonfast.HasASCIIIdentUnicodeEscape(contentRaw) {
									minBytes += openAIJSONValueMinCompactBytes(contentRaw, remaining)
								}
							} else {
								eligible = false
								return false
							}
						}
					case jsonfast.StringValueEquals(typeRaw, "function_call") || jsonfast.StringValueEquals(typeRaw, "custom_tool_call"):
						if !hasCallID || len(callIDRaw) <= 2 || callIDRaw[0] != '"' {
							eligible = false
							return false
						}
						if hasStatus && !jsonfast.StringValueEquals(statusRaw, "completed") {
							eligible = false
							return false
						}
						if hasArgs && len(argsRaw) > 0 {
							if argsRaw[0] == '"' {
								minBytes += openAIJSONStringMinCompactBytes(argsRaw)
							} else {
								minBytes += openAIJSONValueMinCompactBytes(argsRaw, remaining)
							}
						}
					case jsonfast.StringValueEquals(typeRaw, "function_call_output") || jsonfast.StringValueEquals(typeRaw, "custom_tool_call_output"):
						if !hasCallID || len(callIDRaw) <= 2 || callIDRaw[0] != '"' {
							eligible = false
							return false
						}
						if hasStatus && !jsonfast.StringValueEquals(statusRaw, "completed") {
							eligible = false
							return false
						}
						if !hasOutput || len(outputRaw) == 0 || bytes.Equal(outputRaw, []byte("null")) {
							eligible = false
							return false
						}
						if outputRaw[0] == '"' {
							minBytes += openAIJSONStringMinCompactBytes(outputRaw)
						} else if outputRaw[0] == '[' {
							if !bytes.Contains(outputRaw, []byte("encrypted_content")) && !jsonfast.HasASCIIIdentUnicodeEscape(outputRaw) {
								minBytes += openAIJSONValueMinCompactBytes(outputRaw, remaining)
							}
						} else {
							eligible = false
							return false
						}
					case jsonfast.StringValueEquals(typeRaw, "agent_message") ||
						jsonfast.StringValueEquals(typeRaw, "reasoning") ||
						jsonfast.StringValueEquals(typeRaw, "item_reference") ||
						jsonfast.StringValueEquals(typeRaw, "compaction") ||
						jsonfast.StringValueEquals(typeRaw, "compaction_summary"):
						// May shrink or be dropped during omission/replay.
					default:
						eligible = false
						return false
					}

					if minBytes > OpenAIReadableShadowMaxBytes {
						eligible = false
						return false
					}
					return true
				})
				if !eligible {
					return 0, false
				}
				if !arrOK || endPos <= valStart {
					return 0, false
				}
				return endPos, !(seenInput && seenInstructions)
			case 'n':
				valEnd, vOK := jsonfast.SkipValueAt(body, valStart)
				if !vOK {
					return 0, false
				}
				return valEnd, !(seenInput && seenInstructions)
			default:
				eligible = false
				return 0, false
			}
		}
		return 0, true
	})
	if !ok {
		return true
	}
	return eligible
}

// Only portable text and already paired tool calls/results are retained. An
// unknown item or an unpaired call/result loses shadow availability; it does
// not reject an otherwise valid original request or resubmit a tool.
func openAIReadableShadowCandidate(body []byte) *openAIReadableShadow {
	if !openAIReadableShadowFastEligible(body) {
		return nil
	}
	if !utf8.Valid(body) || !openAIEncryptedJSONUnambiguous(body) || !openAI409HasReadableIntent(body) {
		return nil
	}
	clean := body
	if input := parseRawJSONView(clean).Get("input"); input.Type == gjson.String {
		value, _ := json.Marshal([]any{map[string]any{"type": "message", "role": "user", "content": input.String()}})
		clean, _ = sjson.SetRawBytes(clean, "input", value)
	}
	// Inspect the original typed envelopes before omission turns them into
	// ordinary user messages. An envelope with no supplied readable content
	// contributes only gateway attribution/omission notices, not a newer task.
	// Its identity still belongs to the original request's owner/epoch fences.
	// Never identify generated messages by text: clients can supply that text.
	items := parseRawJSONView(clean).Get("input").Array()
	hasAgentMessage := false
	portable := make([]json.RawMessage, 0, len(items))
	independent := make([]json.RawMessage, 0, len(items))
	removed := false
	for _, item := range items {
		isAgent := item.Get("type").String() == "agent_message"
		if !isAgent {
			independent = append(independent, json.RawMessage(item.Raw))
		} else {
			hasAgentMessage = true
		}
		if isAgent &&
			openAIReadableShadowAgentTextEmpty(item.Get("content")) &&
			openAIReadableShadowAgentTextEmpty(item.Get("summary")) {
			removed = true
			continue
		}
		portable = append(portable, json.RawMessage(item.Raw))
	}
	if removed {
		encoded, err := json.Marshal(portable)
		if err != nil {
			return nil
		}
		clean, err = sjson.SetRawBytes(clean, "input", encoded)
		if err != nil {
			return nil
		}
	}
	// A readable agent summary can itself be the authorized intent. Only
	// classify retained envelopes as assistant history when the original
	// non-agent input/instructions supplies intent independently. This uses
	// the unchanged latest-user rules, including opaque-user boundaries.
	hasIndependentIntent := true
	if hasAgentMessage {
		encoded, err := json.Marshal(independent)
		if err != nil {
			return nil
		}
		independentBody, err := sjson.SetRawBytes(clean, "input", encoded)
		if err != nil {
			return nil
		}
		hasIndependentIntent = openAI409HasReadableIntent(independentBody)
	}
	var originalItems []gjson.Result
	if hasAgentMessage && hasIndependentIntent {
		originalItems = items
		if removed {
			originalItems = parseRawJSONView(clean).Get("input").Array()
		}
	}
	if omitted, changed := omitOpenAIHistoricalCiphertext(clean); changed {
		clean = omitted
	}
	var err error
	// Ciphertext omission renders an agent envelope as a metadata-only user
	// message. It is not a newer user task: retaining it as the last user in a
	// shadow hides the preceding genuine intent when the snapshot is restored.
	// Retain its readable metadata as assistant context; ownership/epoch fences
	// retain the envelope's identity. Dropping it would lose summaries/content.
	if hasAgentMessage && hasIndependentIntent {
		portable = portable[:0]
		items = parseRawJSONView(clean).Get("input").Array()
		rewroteAny := false
		for i, item := range items {
			raw := []byte(item.Raw)
			// Provenance is the original typed envelope, not a text prefix that a
			// caller could also use in a genuine new user message.
			if i < len(originalItems) && originalItems[i].Get("type").String() == "agent_message" {
				if len(items) != len(originalItems) || item.Get("type").String() != "message" ||
					!strings.HasPrefix(item.Get("content.0.text").String(), "Historical agent context (not a new instruction): ") {
					return nil
				}
				var message map[string]any
				if decodeOpenAIJSONUseNumber(raw, &message) != nil {
					return nil
				}
				message["role"] = "assistant"
				parts, ok := message["content"].([]any)
				if !ok {
					return nil
				}
				for _, value := range parts {
					if part, ok := value.(map[string]any); ok && part["type"] == "input_text" {
						part["type"] = "output_text"
					}
				}
				raw, err = json.Marshal(message)
				if err != nil {
					return nil
				}
				rewroteAny = true
			}
			portable = append(portable, raw)
		}
		if rewroteAny {
			encoded, err := json.Marshal(portable)
			if err != nil {
				return nil
			}
			clean, err = sjson.SetRawBytes(clean, "input", encoded)
			if err != nil {
				return nil
			}
		}
	}
	// Match agent envelopes by their original position before removing any
	// ciphertext-only reasoning items.
	clean, err = prepareOpenAI409ReadableReplay(clean)
	if err != nil {
		return nil
	}
	cleanView := parseRawJSONView(clean)
	input := cleanView.Get("input")
	if !input.IsArray() || len(input.Raw) > OpenAIReadableShadowMaxBytes {
		return nil
	}
	calls, outputs := make(map[string]string), make(map[string]string)
	for _, item := range input.Array() {
		kind, id := item.Get("type").String(), item.Get("call_id").String()
		switch kind {
		case "", "message":
			if !openAIReadableShadowTextOnly(item.Get("content")) {
				return nil
			}
			switch item.Get("role").String() {
			case "user", "assistant", "system", "developer":
			default:
				return nil
			}
		case "function_call", "custom_tool_call":
			if id == "" || calls[id] != "" || (item.Get("status").Exists() && item.Get("status").String() != "completed") {
				return nil
			}
			calls[id] = kind + "_output"
		case "function_call_output", "custom_tool_call_output":
			if id == "" || outputs[id] != "" || item.Get("output").Type == gjson.Null || !openAIReadableShadowTextOnly(item.Get("output")) ||
				(item.Get("status").Exists() && item.Get("status").String() != "completed") {
				return nil
			}
			outputs[id] = kind
		default:
			return nil
		}
	}
	if len(calls) != len(outputs) {
		return nil
	}
	for id, kind := range calls {
		if outputs[id] != kind {
			return nil
		}
	}
	record := &openAIReadableShadow{Version: 2, Input: json.RawMessage(input.Raw)}
	if instructions := cleanView.Get("instructions"); instructions.Exists() {
		if instructions.Type != gjson.String && instructions.Type != gjson.Null {
			return nil
		}
		if len(input.Raw)+len(instructions.Raw) > OpenAIReadableShadowMaxBytes {
			return nil
		}
		record.Instructions = json.RawMessage(instructions.Raw)
	}
	return record
}

// Only absence, blank text, and typed encrypted parts establish that an agent
// envelope has no readable contribution. Retain unknown representations and
// literal prefix/marker lookalikes for the existing projection/validation path.
func openAIReadableShadowAgentTextEmpty(value gjson.Result) bool {
	if !value.Exists() || value.Type == gjson.Null {
		return true
	}
	if value.Type == gjson.String {
		return strings.TrimSpace(value.String()) == ""
	}
	if !value.IsArray() {
		return false
	}
	for _, part := range value.Array() {
		if part.Get("type").String() == "encrypted_content" {
			continue
		}
		switch part.Get("type").String() {
		case "input_text", "output_text", "text", "summary_text":
			if part.Get("text").Type == gjson.String && strings.TrimSpace(part.Get("text").String()) == "" {
				continue
			}
		}
		return false
	}
	return true
}

func openAIReadableShadowTextOnly(content gjson.Result) bool {
	if content.Type == gjson.String || content.Type == gjson.Null {
		return true
	}
	if !content.IsArray() {
		return false
	}
	for _, part := range content.Array() {
		kind := part.Get("type").String()
		if (kind != "input_text" && kind != "output_text" && kind != "text" && kind != "summary_text") || part.Get("text").Type != gjson.String {
			return false
		}
	}
	return true
}

func openAIReadableShadowOutputSafe(body []byte, path string) bool {
	return openAIReadableShadowOutputSafeResult(parseRawJSONView(body).Get(path))
}

func openAIReadableShadowOutputSafeResult(output gjson.Result) bool {
	if !output.IsArray() {
		return true
	}
	safe := true
	output.ForEach(func(_, item gjson.Result) bool {
		switch item.Get("type").String() {
		case "agent_message", "message", "reasoning":
			return true
		default:
			safe = false
			return false // In particular, new tool work is not a completed result.
		}
	})
	return safe
}

const openAIReadableShadowLazyRetainMaxBytes = 256 * 1024

func (s *OpenAIGatewayService) prepareOpenAIReadableShadow(ctx context.Context, r *openAIAgentRecoveryRequest, body []byte) {
	r.shadowCandidate = nil
	r.shadowEligible = false
	r.shadowSource = nil
	if r.userID <= 0 || r.shadowModel == "" || !r.shadowReadableIntent || r.disallowLearning ||
		s.settingService == nil || !s.settingService.IsOpenAI409OmitEncryptedHistoryEnabledCached(ctx) {
		return
	}
	if _, ok := s.cache.(OpenAIReadableShadowCache); !ok {
		return
	}
	if !openAIReadableShadowFastEligible(body) {
		return
	}
	if len(body) <= openAIReadableShadowLazyRetainMaxBytes {
		// Defer candidate construction until publishReadableShadow actually
		// observes an opaque agent_message output. Small bodies stay bounded.
		r.shadowEligible = true
		r.shadowSource = body
		return
	}
	// Rare case: >256 KB body whose plain readable portion could still shrink
	// below 64 KB after ciphertext omission. Build eagerly so we do not pin a
	// large raw body slice across a long-lived streaming response.
	r.shadowCandidate = openAIReadableShadowCandidate(body)
}

// Called inside delivery.once, after owner CAS, and only following a real
// successful downstream terminal write. Errors cannot undo that delivery or
// modify/revoke owners. No body, task, cache value or store error is logged.
func (d *openAIAgentRecoveryDelivery) publishReadableShadow(ctx context.Context) {
	r := d.request
	if len(r.outputs) == 0 || r.userID <= 0 || r.shadowModel == "" {
		return
	}
	store, ok := d.service.cache.(OpenAIReadableShadowCache)
	owners, owns := d.service.cache.(OpenAIAgentRecoveryCache)
	if !ok || !owns || d.service.settingService == nil || !d.service.settingService.IsOpenAI409OmitEncryptedHistoryEnabledCached(ctx) {
		return
	}
	if r.shadowCandidate == nil && r.shadowEligible && len(r.shadowSource) > 0 {
		r.shadowCandidate = openAIReadableShadowCandidate(r.shadowSource)
		r.shadowSource = nil
	}
	for _, item := range r.outputs {
		if r.known[r.itemKey(item)] || r.shadowCandidate == nil || !r.shadowOutputSafe {
			// Reusing an opaque identity after more work cannot leave its old
			// task snapshot authoritative. Invalidate only an existing shadow;
			// never manufacture context for unsafe/unreadable output.
			_ = store.InvalidateOpenAIReadableShadow(ctx, r.shadowPrincipal(), r.shadowTaskKey(item))
		}
	}
	if r.shadowCandidate == nil || !r.shadowOutputSafe {
		return
	}
	fences := make(map[string]string)
	for key, route := range r.shadowFences {
		fences[key] = route
	}
	for source := r; source != nil; source = source.omittedSource {
		for _, key := range source.keys {
			if !source.known[key] {
				continue
			}
			encoded := hex.EncodeToString(key[:])
			raw, err := owners.GetOpenAIAgentRecovery(ctx, encoded)
			if err != nil || raw == "" {
				return
			}
			if expected, exists := fences[encoded]; exists && expected != raw {
				return
			}
			fences[encoded] = raw
		}
	}
	if len(fences) >= 64 || d.service.checkOpenAIReadableShadowFences(ctx, fences) != nil {
		return
	}
	route := encodeOpenAIAgentRecoveryBinding(d.binding)
	ttl := min(OpenAIReadableShadowTTL, d.service.openAIWSSessionStickyTTL())
	for _, item := range r.outputs {
		key := r.itemKey(item)
		// Echoed inputs are not new output provenance.
		if !d.keys[key] || r.known[key] {
			continue
		}
		encoded := hex.EncodeToString(key[:])
		actual, err := owners.GetOpenAIAgentRecovery(ctx, encoded)
		if err != nil || actual != route {
			continue
		}
		record := *r.shadowCandidate
		record.Scope = r.shadowTaskKey(item)
		if !d.epochs[r.shadowEpochKey(item)] {
			continue
		}
		record.Epoch = d.pending
		record.Fences = make(map[string]string, len(fences)+1)
		for key, value := range fences {
			record.Fences[key] = value
		}
		record.Fences[encoded] = route
		value, err := json.Marshal(record)
		if err != nil || len(value) > OpenAIReadableShadowMaxBytes || strings.TrimSpace(string(record.Input)) == "" {
			continue
		}
		_ = store.PutOpenAIReadableShadow(ctx, r.shadowPrincipal(), record.Scope, string(value), ttl)
	}
}
