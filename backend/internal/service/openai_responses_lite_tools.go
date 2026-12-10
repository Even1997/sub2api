package service

import (
	"bytes"
	"fmt"
	"reflect"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/jsonfast"
	"github.com/tidwall/sjson"
)

type openAIResponsesLiteValidationError struct {
	param   string
	message string
}

func (e *openAIResponsesLiteValidationError) Error() string { return e.message }

func newOpenAIResponsesLiteValidationError(param, format string, args ...any) error {
	return &openAIResponsesLiteValidationError{param: param, message: fmt.Sprintf(format, args...)}
}

// normalizeOpenAIResponsesLiteTools applies the Responses Lite request
// contract: reasoning must cover all turns, and private namespace declarations
// use the input.additional_tools carrier. Other top-level tools must belong to
// the small set accepted by the Lite endpoint; rejecting unsupported hosted
// tools is intentional because silently dropping them would change behavior.
func normalizeOpenAIResponsesLiteTools(reqBody map[string]any) (bool, error) {
	if reqBody == nil {
		return false, nil
	}
	if parallel, exists := reqBody["parallel_tool_calls"]; exists {
		if _, ok := parallel.(bool); !ok {
			return false, newOpenAIResponsesLiteValidationError("parallel_tool_calls", "responses Lite requires parallel_tool_calls to be a boolean")
		}
	}
	if rawReasoning, exists := reqBody["reasoning"]; exists && rawReasoning != nil {
		if _, ok := rawReasoning.(map[string]any); !ok {
			return false, newOpenAIResponsesLiteValidationError("reasoning", "responses Lite requires reasoning to be an object")
		}
	}
	rawTools, exists := reqBody["tools"]
	if !exists || rawTools == nil {
		changed, err := ensureOpenAIResponsesLiteReasoningContext(reqBody)
		if err != nil {
			return false, err
		}
		return ensureOpenAIResponsesLiteParallelToolCalls(reqBody, changed)
	}
	tools, ok := rawTools.([]any)
	if !ok {
		return false, newOpenAIResponsesLiteValidationError("tools", "responses Lite requires tools to be an array")
	}

	topLevelTools := make([]any, 0, len(tools))
	namespaceTools := make([]any, 0, len(tools))
	for index, rawTool := range tools {
		if customTool, ok := rawTool.(string); ok {
			if strings.TrimSpace(customTool) == "" {
				return false, fmt.Errorf("responses Lite custom tool at index %d must not be empty", index)
			}
			topLevelTools = append(topLevelTools, rawTool)
			continue
		}
		tool, ok := rawTool.(map[string]any)
		if !ok {
			return false, fmt.Errorf("responses Lite tool at index %d must be an object", index)
		}
		toolType := strings.TrimSpace(firstNonEmptyString(tool["type"]))
		switch toolType {
		case "function", "custom", "tool_search":
			topLevelTools = append(topLevelTools, rawTool)
		case "namespace":
			namespaceTools = append(namespaceTools, rawTool)
		case "":
			return false, fmt.Errorf("responses Lite tool at index %d is missing type", index)
		default:
			return false, fmt.Errorf("responses Lite does not support top-level tool type %q at index %d", toolType, index)
		}
	}
	if len(namespaceTools) == 0 {
		changed, err := ensureOpenAIResponsesLiteReasoningContext(reqBody)
		if err != nil {
			return false, err
		}
		return ensureOpenAIResponsesLiteParallelToolCalls(reqBody, changed)
	}

	input, err := appendOpenAIResponsesLiteAdditionalTools(reqBody["input"], namespaceTools)
	if err != nil {
		return false, err
	}
	if _, err := ensureOpenAIResponsesLiteReasoningContext(reqBody); err != nil {
		return false, err
	}
	reqBody["input"] = input
	if len(topLevelTools) == 0 {
		delete(reqBody, "tools")
	} else {
		reqBody["tools"] = topLevelTools
	}
	return ensureOpenAIResponsesLiteParallelToolCalls(reqBody, true)
}

func ensureOpenAIResponsesLiteParallelToolCalls(reqBody map[string]any, changed bool) (bool, error) {
	parallel, exists := reqBody["parallel_tool_calls"]
	if exists {
		if _, ok := parallel.(bool); !ok {
			return false, newOpenAIResponsesLiteValidationError("parallel_tool_calls", "responses Lite requires parallel_tool_calls to be a boolean")
		}
	}
	if parallel == false {
		return changed, nil
	}
	reqBody["parallel_tool_calls"] = false
	return true, nil
}

func ensureOpenAIResponsesLiteReasoningContext(reqBody map[string]any) (bool, error) {
	rawReasoning, exists := reqBody["reasoning"]
	if !exists || rawReasoning == nil {
		reqBody["reasoning"] = map[string]any{"context": "all_turns"}
		return true, nil
	}
	reasoning, ok := rawReasoning.(map[string]any)
	if !ok {
		return false, newOpenAIResponsesLiteValidationError("reasoning", "responses Lite requires reasoning to be an object")
	}
	if context, ok := reasoning["context"].(string); ok && context == "all_turns" {
		return false, nil
	}
	reasoning["context"] = "all_turns"
	return true, nil
}

func appendOpenAIResponsesLiteAdditionalTools(input any, namespaceTools []any) ([]any, error) {
	var items []any
	switch typed := input.(type) {
	case nil:
		items = make([]any, 0, 1)
	case string:
		items = []any{map[string]any{
			"type":    "message",
			"role":    "user",
			"content": typed,
		}}
	case []any:
		items = typed
	default:
		return nil, fmt.Errorf("responses Lite namespace tools require input to be a string or array")
	}

	var target map[string]any
	var targetTools []any
	var allAdditionalTools []any
	for _, rawItem := range items {
		item, ok := rawItem.(map[string]any)
		if !ok || strings.TrimSpace(firstNonEmptyString(item["type"])) != "additional_tools" {
			continue
		}
		rawAdditionalTools, exists := item["tools"]
		additionalTools := []any(nil)
		toolsOK := true
		if exists && rawAdditionalTools != nil {
			additionalTools, toolsOK = rawAdditionalTools.([]any)
		}
		if !toolsOK {
			return nil, fmt.Errorf("responses Lite input.additional_tools tools must be an array")
		}
		if target == nil {
			target = item
			targetTools = additionalTools
		}
		allAdditionalTools = append(allAdditionalTools, additionalTools...)
	}

	merged, err := mergeOpenAIResponsesLiteAdditionalTools(allAdditionalTools, namespaceTools)
	if err != nil {
		return nil, err
	}
	newTools := merged[len(allAdditionalTools):]
	if target != nil {
		if len(newTools) > 0 {
			target["tools"] = append(append([]any(nil), targetTools...), newTools...)
		}
		return items, nil
	}

	items = append(items, map[string]any{
		"type":  "additional_tools",
		"role":  "developer",
		"tools": newTools,
	})
	return items, nil
}

func mergeOpenAIResponsesLiteAdditionalTools(existing []any, moved []any) ([]any, error) {
	merged := append([]any(nil), existing...)
	seen := make(map[string]any, len(existing)+len(moved))
	for _, rawTool := range existing {
		if identity := openAIResponsesLiteToolIdentity(rawTool); identity != "" {
			if previous, exists := seen[identity]; exists && !reflect.DeepEqual(previous, rawTool) {
				return nil, fmt.Errorf("responses Lite additional_tools contains conflicting definitions for %s", openAIResponsesLiteToolIdentityForError(rawTool))
			}
			seen[identity] = rawTool
		}
	}
	for _, rawTool := range moved {
		identity := openAIResponsesLiteToolIdentity(rawTool)
		if identity != "" {
			if previous, exists := seen[identity]; exists {
				if reflect.DeepEqual(previous, rawTool) {
					continue
				}
				return nil, fmt.Errorf("responses Lite additional_tools conflicts with migrated %s", openAIResponsesLiteToolIdentityForError(rawTool))
			}
			seen[identity] = rawTool
		}
		merged = append(merged, rawTool)
	}
	return merged, nil
}

func openAIResponsesLiteToolIdentity(rawTool any) string {
	tool, ok := rawTool.(map[string]any)
	if !ok {
		return ""
	}
	toolType := strings.TrimSpace(firstNonEmptyString(tool["type"]))
	name := strings.TrimSpace(firstNonEmptyString(tool["name"]))
	if toolType == "" || name == "" {
		return ""
	}
	return toolType + "\x00" + name
}

func openAIResponsesLiteToolIdentityForError(rawTool any) string {
	tool, _ := rawTool.(map[string]any)
	return fmt.Sprintf("tool type %q name %q", strings.TrimSpace(firstNonEmptyString(tool["type"])), strings.TrimSpace(firstNonEmptyString(tool["name"])))
}

func normalizeOpenAIResponsesLiteToolsPayload(body []byte) ([]byte, bool, error) {
	if out, changed, err, handled := normalizeOpenAIResponsesLiteToolsPayloadFast(body); handled {
		return out, changed, err
	}
	var requestBody map[string]any
	if err := decodeOpenAIJSONUseNumber(body, &requestBody); err != nil {
		return body, false, fmt.Errorf("decode responses Lite request body: %w", err)
	}
	changed, err := normalizeOpenAIResponsesLiteTools(requestBody)
	if err != nil || !changed {
		return body, false, err
	}
	rebuilt, err := marshalOpenAIUpstreamJSON(requestBody)
	if err != nil {
		return body, false, fmt.Errorf("encode responses Lite request body: %w", err)
	}
	return rebuilt, true, nil
}

func normalizeOpenAIResponsesLiteToolsPayloadFast(body []byte) ([]byte, bool, error, bool) {
	var parallelRaw, reasoningRaw, toolsRaw []byte
	var parallelCount, reasoningCount, toolsCount int
	var escapedTarget bool
	stopped, valid := jsonfast.ScanValidObjectFields(body, func(key, quoted []byte, needsDecode bool, s, e int) bool {
		switch {
		case jsonfast.KeyEquals(key, quoted, needsDecode, "parallel_tool_calls"):
			parallelRaw = body[s:e]
			parallelCount++
			if needsDecode {
				escapedTarget = true
			}
		case jsonfast.KeyEquals(key, quoted, needsDecode, "reasoning"):
			reasoningRaw = body[s:e]
			reasoningCount++
			if needsDecode {
				escapedTarget = true
			}
		case jsonfast.KeyEquals(key, quoted, needsDecode, "tools"):
			toolsRaw = body[s:e]
			toolsCount++
			if needsDecode {
				escapedTarget = true
			}
		}
		return true
	})
	if stopped || !valid || escapedTarget || parallelCount > 1 || reasoningCount > 1 || toolsCount > 1 {
		return nil, false, nil, false
	}

	parallelIsFalse := false
	if parallelCount == 1 {
		if bytes.Equal(parallelRaw, []byte("false")) {
			parallelIsFalse = true
		} else if !bytes.Equal(parallelRaw, []byte("true")) {
			return body, false, newOpenAIResponsesLiteValidationError("parallel_tool_calls", "responses Lite requires parallel_tool_calls to be a boolean"), true
		}
	}

	reasoningIsNullOrMissing := reasoningCount == 0 || bytes.Equal(reasoningRaw, []byte("null"))
	if !reasoningIsNullOrMissing && (len(reasoningRaw) == 0 || reasoningRaw[0] != '{') {
		return body, false, newOpenAIResponsesLiteValidationError("reasoning", "responses Lite requires reasoning to be an object"), true
	}

	if toolsCount == 1 && !bytes.Equal(toolsRaw, []byte("null")) {
		if len(toolsRaw) == 0 || toolsRaw[0] != '[' {
			return body, false, newOpenAIResponsesLiteValidationError("tools", "responses Lite requires tools to be an array"), true
		}
		var tools []any
		if err := decodeOpenAIJSONUseNumber(toolsRaw, &tools); err != nil {
			return nil, false, nil, false
		}
		for index, rawTool := range tools {
			if customTool, ok := rawTool.(string); ok {
				if strings.TrimSpace(customTool) == "" {
					return body, false, fmt.Errorf("responses Lite custom tool at index %d must not be empty", index), true
				}
				continue
			}
			tool, ok := rawTool.(map[string]any)
			if !ok {
				return body, false, fmt.Errorf("responses Lite tool at index %d must be an object", index), true
			}
			toolType := strings.TrimSpace(firstNonEmptyString(tool["type"]))
			switch toolType {
			case "function", "custom", "tool_search":
			case "namespace":
				// Migrating namespace tools mutates input.additional_tools; use full decoder.
				return nil, false, nil, false
			case "":
				return body, false, fmt.Errorf("responses Lite tool at index %d is missing type", index), true
			default:
				return body, false, fmt.Errorf("responses Lite does not support top-level tool type %q at index %d", toolType, index), true
			}
		}
	}

	var patchedReasoning []byte
	needReasoningPatch := false
	if reasoningIsNullOrMissing {
		patchedReasoning = []byte(`{"context":"all_turns"}`)
		needReasoningPatch = true
	} else {
		var reasoningMap map[string]any
		if err := decodeOpenAIJSONUseNumber(reasoningRaw, &reasoningMap); err != nil {
			return nil, false, nil, false
		}
		if ctxVal, ok := reasoningMap["context"].(string); !ok || ctxVal != "all_turns" {
			reasoningMap["context"] = "all_turns"
			encoded, err := marshalOpenAIUpstreamJSON(reasoningMap)
			if err != nil {
				return body, false, fmt.Errorf("encode responses Lite request body: %w", err), true
			}
			patchedReasoning = encoded
			needReasoningPatch = true
		}
	}

	needParallelPatch := !parallelIsFalse
	if !needReasoningPatch && !needParallelPatch {
		return body, false, nil, true
	}

	out := body
	var err error
	if needReasoningPatch {
		out, err = sjson.SetRawBytes(out, "reasoning", patchedReasoning)
		if err != nil {
			return nil, false, nil, false
		}
	}
	if needParallelPatch {
		out, err = sjson.SetBytes(out, "parallel_tool_calls", false)
		if err != nil {
			return nil, false, nil, false
		}
	}
	return out, true, nil, true
}

func normalizeOpenAIResponsesLiteParallelToolCallsPayload(body []byte) ([]byte, bool, error) {
	if out, changed, err, handled := normalizeOpenAIResponsesLiteParallelToolCallsPayloadFast(body); handled {
		return out, changed, err
	}
	var requestBody map[string]any
	if err := decodeOpenAIJSONUseNumber(body, &requestBody); err != nil {
		return body, false, fmt.Errorf("decode responses Lite request body: %w", err)
	}
	changed, err := ensureOpenAIResponsesLiteParallelToolCalls(requestBody, false)
	if err != nil || !changed {
		return body, false, err
	}
	rebuilt, err := marshalOpenAIUpstreamJSON(requestBody)
	if err != nil {
		return body, false, fmt.Errorf("encode responses Lite request body: %w", err)
	}
	return rebuilt, true, nil
}

func normalizeOpenAIResponsesLiteParallelToolCallsPayloadFast(body []byte) ([]byte, bool, error, bool) {
	var parallelRaw []byte
	parallelCount := 0
	escapedTarget := false
	stopped, valid := jsonfast.ScanValidObjectFields(body, func(key, quoted []byte, needsDecode bool, s, e int) bool {
		if jsonfast.KeyEquals(key, quoted, needsDecode, "parallel_tool_calls") {
			parallelRaw = body[s:e]
			parallelCount++
			if needsDecode {
				escapedTarget = true
			}
		}
		return true
	})
	if stopped || !valid || escapedTarget || parallelCount > 1 {
		return nil, false, nil, false
	}
	if parallelCount == 1 {
		if bytes.Equal(parallelRaw, []byte("false")) {
			return body, false, nil, true
		}
		if !bytes.Equal(parallelRaw, []byte("true")) {
			return body, false, newOpenAIResponsesLiteValidationError("parallel_tool_calls", "responses Lite requires parallel_tool_calls to be a boolean"), true
		}
	}
	out, err := sjson.SetBytes(body, "parallel_tool_calls", false)
	if err != nil {
		return nil, false, nil, false
	}
	return out, true, nil, true
}

func normalizeOpenAIResponsesLitePayloadForAccount(body []byte, account *Account) ([]byte, bool, error) {
	if account == nil || !account.IsOpenAI() {
		return body, false, nil
	}
	if account.IsOpenAIOAuthLike() {
		return normalizeOpenAIResponsesLiteToolsPayload(body)
	}
	return normalizeOpenAIResponsesLiteParallelToolCallsPayload(body)
}
