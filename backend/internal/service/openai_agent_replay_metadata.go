package service

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/pkg/jsonfast"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"go.uber.org/zap"
)

// PrepareOpenAIAgentReplayBody is a pre-snapshot stage, never a final-wire
// exemption. Only output metadata is portable here. Readable reasoning,
// ciphertext, tool relationships, array order and JSON numbers remain intact.
// The caller must forward these bytes and freeze them before account builders.
func (s *OpenAIGatewayService) PrepareOpenAIAgentReplayBody(body []byte) ([]byte, error) {
	if !s.preserveOpenAIAgentHistory(body) {
		return body, nil
	}
	if !utf8.Valid(body) || !openAIEncryptedJSONUnambiguous(body) {
		return nil, openAIAgentRecoveryError("wire_changed")
	}
	return normalizeOpenAIReplayMetadata(body)
}

// Derive the selected account's native input from the immutable source before
// other builders run. OAuth stateless metadata and administrator-enabled manual
// timezone normalization are the only permitted projections here.
func (s *OpenAIGatewayService) prepareOpenAIAgentOAuthReplay(ctx context.Context, account *Account, body []byte) (context.Context, []byte, error) {
	r := openAIAgentRecoveryFromContext(ctx)
	if r == nil || !r.disableOwnerBinding || !r.preservesHistory() || r.omittedHistory || r.omitted400History || account == nil || !account.IsOpenAI() {
		return ctx, body, nil
	}
	if len(r.replaySource) == 0 || openAIAgentRecoveryInputDigest(body) != r.inputDigest ||
		openAI409ControlsDigest(body) != openAI409ControlsDigest(r.replaySource) {
		return ctx, nil, openAIAgentRecoveryRefusal(ctx, "input_integrity")
	}
	projected, err := s.projectOpenAIAgentAccountReplay(ctx, account, r.replaySource, "http")
	if err != nil {
		return ctx, nil, err
	}
	next, err := sjson.SetRawBytes(body, "input", []byte(gjson.GetBytes(projected, "input").Raw))
	if err != nil {
		return ctx, nil, err
	}
	if tools := gjson.GetBytes(projected, "tools"); tools.Exists() {
		next, err = sjson.SetRawBytes(next, "tools", []byte(tools.Raw))
		if err != nil {
			return ctx, nil, err
		}
	}
	private := *r
	private.nativeInputDigest = openAIAgentRecoveryInputDigest(projected)
	private.nativeReplayPrepared = true
	private.nativeAccountID = account.ID
	return context.WithValue(ctx, openAIAgentRecoveryContextKey{}, &private), next, nil
}

func (s *OpenAIGatewayService) projectOpenAIAgentAccountReplay(ctx context.Context, account *Account, source []byte, transport string) ([]byte, error) {
	projected := append([]byte(nil), source...)
	if account.UsesOpenAICodexProtocol() {
		var err error
		projected, err = projectOpenAIOAuthReasoningMetadata(projected)
		if err != nil {
			return nil, err
		}
	}
	// Auto mode retains its existing transport-boundary body preservation.
	return s.normalizeRequestTimezone(ctx, account, projected, transport), nil
}

// Match the existing OAuth stateless reasoning contract without its general
// input filter: no readable content, ciphertext, item or tool relationship is
// removed. Missing/null summary becomes []; a nonempty summary stays exact.
func projectOpenAIOAuthReasoningMetadata(body []byte) ([]byte, error) {
	var source map[string]any
	if err := decodeOpenAIJSONUseNumber(body, &source); err != nil {
		return nil, err
	}
	input, _ := source["input"].([]any)
	for _, value := range input {
		item, ok := value.(map[string]any)
		if !ok || strings.TrimSpace(firstNonEmptyString(item["type"])) != "reasoning" {
			continue
		}
		delete(item, "id")
		if item["summary"] == nil {
			item["summary"] = []any{}
		}
	}
	encoded, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	return sjson.SetRawBytes(body, "input", encoded)
}

func normalizeOpenAIResponsesReasoningContentReplayProtected(body []byte, protected bool) ([]byte, bool, error) {
	if protected {
		return body, false, nil
	}
	return normalizeOpenAIResponsesReasoningContentReplay(body)
}

func normalizeOpenAIAPIKeyStoreFalseReasoningReplayProtected(body []byte, knownStoreFalse, protected bool) ([]byte, bool, error) {
	if protected {
		return body, false, nil
	}
	return normalizeOpenAIAPIKeyStoreFalseReasoningReplay(body, knownStoreFalse)
}

// The allowlist is internal and fixed. Never attach bodies, ciphertext, item
// digests, route URLs or credentials, including in unexpected-stage fallback.
func openAIAgentRecoveryRefusal(ctx context.Context, stage string) error {
	switch stage {
	case "input_integrity", "body_unreadable", "unsupported_adapter", "route_identity":
	default:
		stage = "route_identity"
	}
	if r := openAIAgentRecoveryFromContext(ctx); r != nil && r.disableOwnerBinding {
		logger.FromContext(ctx).Warn("openai.encrypted_agent_recovery_refused", zap.String("stage", stage))
	}
	return openAIRecoveryDiagnosticError("wire_changed", stage, openAIAgentRecoveryFromContext(ctx))
}

// Shared with readable Beta preparation. This deliberately excludes OAuth
// system promotion, namespace flattening, timezone and call reconstruction.
func normalizeOpenAIReplayMetadata(body []byte) ([]byte, error) {
	clean, _, err := sanitizeOpenAIResponsesInputItemIDs(body)
	if err != nil {
		return nil, err
	}
	if unchanged, ok := openAIReplayMetadataUnchangedFast(clean); ok && unchanged {
		return clean, nil
	}
	var source map[string]any
	if err := decodeOpenAIJSONUseNumber(clean, &source); err != nil {
		return nil, err
	}
	input, _ := source["input"].([]any)
	storeFalse := gjson.GetBytes(clean, "store").Type == gjson.False
	changed := false
	for _, value := range input {
		item, ok := value.(map[string]any)
		if !ok || strings.TrimSpace(firstNonEmptyString(item["type"])) != "reasoning" {
			continue
		}
		if _, exists := item["status"]; exists {
			delete(item, "status")
			changed = true
		}
		encrypted, _ := item["encrypted_content"].(string)
		if !storeFalse || strings.TrimSpace(encrypted) == "" {
			continue
		}
		if strings.HasPrefix(strings.TrimSpace(firstNonEmptyString(item["id"])), "rs_") {
			delete(item, "id")
			changed = true
		}
		if item["summary"] == nil {
			item["summary"] = []any{}
			changed = true
		}
	}
	if !changed {
		return clean, nil
	}
	encoded, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	return sjson.SetRawBytes(clean, "input", encoded)
}

func openAIReplayMetadataUnchangedFast(clean []byte) (unchanged bool, ok bool) {
	// Quick pass when "reasoning" cannot appear anywhere in the valid object.
	if !bytes.Contains(clean, []byte("reasoning")) && !jsonfast.HasASCIIIdentUnicodeEscape(clean) {
		trimmed := bytes.TrimSpace(clean)
		if len(trimmed) > 0 && trimmed[0] == '{' && jsonfast.Valid(clean) {
			return true, true
		}
		return false, false
	}
	var inputPos int = -1
	inputCount := 0
	storeCount := 0
	storeFalse := false
	stopped, valid := jsonfast.ScanValidObjectFields(clean, func(key, quoted []byte, needsDecode bool, s, e int) bool {
		switch {
		case jsonfast.KeyEquals(key, quoted, needsDecode, "store"):
			if storeCount == 0 {
				storeFalse = bytes.Equal(clean[s:e], []byte("false"))
			}
			storeCount++
		case jsonfast.KeyEquals(key, quoted, needsDecode, "input"):
			inputPos = s
			inputCount++
		}
		return true
	})
	if stopped || !valid || inputCount > 1 || storeCount > 1 {
		return false, false
	}
	if inputCount == 0 || inputPos < 0 || inputPos >= len(clean) || clean[inputPos] != '[' {
		return true, true
	}
	needsChange := false
	_, arrOK := jsonfast.StreamArrayItemsFrom(clean, inputPos, func(itemStart int) (int, bool) {
		if itemStart >= len(clean) || clean[itemStart] != '{' {
			return 0, true
		}
		var typeRaw, encRaw, idRaw, summaryRaw []byte
		var hasType, hasStatus, hasEnc, hasID, hasSummary bool
		itemEnd, objOK := jsonfast.ScanObjectFieldsFrom(clean, itemStart, func(k, q []byte, nd bool, s, e int) bool {
			switch {
			case jsonfast.KeyEquals(k, q, nd, "type"):
				typeRaw, hasType = clean[s:e], true
			case jsonfast.KeyEquals(k, q, nd, "status"):
				hasStatus = true
			case jsonfast.KeyEquals(k, q, nd, "encrypted_content"):
				encRaw, hasEnc = clean[s:e], true
			case jsonfast.KeyEquals(k, q, nd, "id"):
				idRaw, hasID = clean[s:e], true
			case jsonfast.KeyEquals(k, q, nd, "summary"):
				summaryRaw, hasSummary = clean[s:e], true
			}
			return true
		})
		if !objOK {
			needsChange = true
			return 0, false
		}
		if !hasType {
			return itemEnd, true
		}
		typeStr, typeOK := jsonfast.StringValueView(typeRaw)
		if !typeOK || strings.TrimSpace(typeStr) != "reasoning" {
			return itemEnd, true
		}
		if hasStatus {
			needsChange = true
			return 0, false
		}
		if !storeFalse || !hasEnc {
			return itemEnd, true
		}
		encStr, encOK := jsonfast.StringValueView(encRaw)
		if !encOK || strings.TrimSpace(encStr) == "" {
			return itemEnd, true
		}
		if hasID {
			if idStr, idOK := jsonfast.StringValueView(idRaw); idOK && strings.HasPrefix(strings.TrimSpace(idStr), "rs_") {
				needsChange = true
				return 0, false
			}
		}
		if !hasSummary || bytes.Equal(summaryRaw, []byte("null")) {
			needsChange = true
			return 0, false
		}
		return itemEnd, true
	})
	if !arrOK {
		return false, false
	}
	return !needsChange, true
}
