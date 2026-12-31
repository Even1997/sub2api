package service

import (
	"bytes"
	"errors"
	"fmt"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/jsonfast"
)

const openAIResponsesInputTextMaxChars = 10000000

// Only the Codex adapter rewrites call IDs. Distinct IDs can collapse after
// prefix normalization or shortening, so validate before orphan cleanup.
func validateCodexCustomToolPairs(input, original []any, preserveIDs bool) error {
	var calls map[string]int
	for i, raw := range input {
		item, _ := raw.(map[string]any)
		switch item["type"] {
		case "item_reference":
			return nil
		case "custom_tool_call":
			id, _ := item["call_id"].(string)
			if strings.TrimSpace(id) == "" {
				return fmt.Errorf("input[%d].custom_tool_call requires a call_id", i)
			}
			if calls == nil {
				calls = make(map[string]int)
			}
			if _, exists := calls[id]; exists {
				return fmt.Errorf("input[%d].custom_tool_call has a duplicate call_id after normalization", i)
			}
			calls[id] = i
		}
	}
	if len(calls) == 0 {
		return nil
	}
	var repeated map[string]string
	for i, raw := range input {
		item, _ := raw.(map[string]any)
		if item["type"] != "custom_tool_call_output" {
			continue
		}
		id, _ := item["call_id"].(string)
		if call, ok := calls[id]; ok {
			if call >= i || item["output"] == nil {
				return fmt.Errorf("input[%d].custom_tool_call_output must follow a unique matching call", i)
			}
			if call < 0 {
				if repeated == nil {
					repeated = make(map[string]string)
				}
				repeated[id] = ""
			}
			calls[id] = -1
		}
	}
	// Multiple results for one original ID are valid here. Never combine
	// different IDs that happen to share a Codex prefix or shortened ID.
	if len(repeated) > 0 {
		for i, raw := range original {
			item, _ := raw.(map[string]any)
			if item["type"] != "custom_tool_call_output" {
				continue
			}
			id, _ := item["call_id"].(string)
			if strings.TrimSpace(id) == "" {
				id, _ = item["id"].(string)
			}
			normalized := normalizeCodexFilterCallID("custom_tool_call_output", id, preserveIDs)
			if first, ok := repeated[normalized]; ok {
				if first != "" && first != id {
					return fmt.Errorf("input[%d].custom_tool_call_output has a duplicate call_id after normalization", i)
				}
				repeated[normalized] = id
			}
		}
	}
	for _, i := range calls {
		if i >= 0 {
			return fmt.Errorf("input[%d].custom_tool_call is missing its custom_tool_call_output", i)
		}
	}
	return nil
}

// Only reject the expensive decode when all recognized output types contain
// the common marker. If a future type does not, preserve the full path.
func openAIResponsesMayNeedOrphanCleanup(body []byte) bool {
	return openAIResponsesMayNeedOrphanCleanupWithTypes(body, codexToolCallOutputItemTypes[:])
}

func openAIResponsesMayNeedOrphanCleanupWithTypes(body []byte, outputTypes []string) bool {
	if bytes.Contains(body, []byte("_output")) || jsonfast.HasASCIIIdentUnicodeEscape(body) {
		return true
	}
	for _, outputType := range outputTypes {
		if !strings.Contains(outputType, "_output") {
			return true
		}
	}
	return !jsonfast.Valid(body)
}

// The WS bridge may still need to join a video result to the preceding turn.
// Keep it intact until replay, even when this input contains only the result.
func openAIResponsesOrphanCleanupCandidate(typ string) bool {
	typ = strings.TrimSpace(typ)
	return isCodexToolCallOutputItemType(typ) && !isCodexVideoCallItemType(typ)
}

// sanitizeOpenAIResponsesOrphanToolOutputs removes tool-output items that have
// no matching call or item reference anywhere in the current input. Named
// function outputs without a call ID are standalone inputs, not orphan results.
func sanitizeOpenAIResponsesOrphanToolOutputs(reqBody map[string]any, input []any, hasPreviousResponseID bool) bool {
	changed, _ := filterOpenAIResponsesToolOutputs(reqBody, input, hasPreviousResponseID)
	return changed
}

var errOpenAIOrphanCustomOutput = errors.New("custom_tool_call_output requires the original custom_tool_call or a matching item_reference")

// At a transport boundary, losing a custom result must abort the request.
// Keep the alias and reference checks shared with the compatibility filter.
func filterOpenAIResponsesToolOutputs(reqBody map[string]any, input []any, hasPreviousResponseID bool) (changed, orphanCustom bool) {
	if len(input) == 0 || hasPreviousResponseID {
		return false, false
	}

	// In a paired history, only one of each two items provides a context ID.
	contextIDs := make(map[string]struct{}, len(input)/2)
	aliases := make(map[string]string)
	for _, rawItem := range input {
		item, ok := rawItem.(map[string]any)
		if !ok {
			continue
		}
		itemType := firstNonEmptyString(item["type"])
		if itemType == "item_reference" {
			if id := firstNonEmptyString(item["id"]); id != "" {
				contextIDs[id] = struct{}{}
			}
			continue
		}
		// A video call cannot supply context for an unrelated function output.
		if !isCodexToolCallContextItemType(itemType) || isCodexVideoCallItemType(itemType) {
			continue
		}
		if id := firstNonEmptyString(item["call_id"], item["id"]); id != "" {
			contextIDs[id] = struct{}{}
			if itemType == "function_call" || itemType == "custom_tool_call" {
				pair := codexToolPairID(itemType, id)
				if _, exists := aliases[pair]; exists {
					aliases[pair] = "" // No unique issuer. Never guess between aliases.
				} else {
					aliases[pair] = id
				}
			}
		}
	}

	var normalized []any
	aligned := false
	keepFrom := 0
	for i, rawItem := range input {
		item, ok := rawItem.(map[string]any)
		if !ok {
			continue
		}
		itemType := firstNonEmptyString(item["type"])
		if !openAIResponsesOrphanCleanupCandidate(itemType) {
			continue
		}

		callID := firstNonEmptyString(item["call_id"])
		// Codex sends externally supplied inputs (such as task delegation) as
		// named function outputs without a preceding function call. Preserve
		// their native type, namespace and output instead of silently dropping
		// the request that started the turn.
		if callID == "" && itemType == "function_call_output" && firstNonEmptyString(item["name"]) != "" {
			continue
		}
		if _, matched := contextIDs[callID]; matched {
			continue
		}
		if itemType == "function_call_output" || itemType == "custom_tool_call_output" {
			if original := aliases[codexToolPairID(itemType, callID)]; original != "" {
				// Native WS keeps the original call ID. Its result must use
				// the same spelling, even when the client projected the alias.
				item["call_id"] = original
				aligned = true
				continue
			}
		}

		if itemType == "custom_tool_call_output" {
			orphanCustom = true
		}
		if normalized == nil {
			normalized = make([]any, 0, len(input)-1)
		}
		normalized = append(normalized, input[keepFrom:i]...)
		keepFrom = i + 1
	}
	if normalized == nil {
		return aligned, false
	}
	reqBody["input"] = append(normalized, input[keepFrom:]...)
	return true, orphanCustom
}

func truncateOpenAIResponsesInputText(_ map[string]any) bool {
	// Do not silently rewrite client or tool output. If an upstream enforces a
	// text limit, forwarding the original value preserves its explicit error for
	// the client and the normal Ops error pipeline. This compatibility shim is
	// retained until the two callers can remove the old mutation hook together.
	return false
}

func openAIResponsesInputMayNeedTruncation(_ []byte) bool {
	// See truncateOpenAIResponsesInputText. Returning false also avoids decoding
	// very large bodies solely for a mutation that must not happen.
	return false
}
