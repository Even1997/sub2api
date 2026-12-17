package service

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/pkg/jsonfast"
	"github.com/tidwall/gjson"
)

// Older clients also use an empty string to mean no call identity.
func clientToolIDAbsent(id gjson.Result) bool {
	return !id.Exists() || (id.Type == gjson.String && strings.TrimSpace(id.Str) == "")
}

// IsOpenAIStandaloneClientContext guards the known Codex context envelopes.
func IsOpenAIStandaloneClientContext(item gjson.Result) bool {
	status := item.Get("status")
	return clientToolIDAbsent(item.Get("call_id")) && clientToolIDAbsent(item.Get("tool_call_id")) &&
		(!status.Exists() || status.Str == "completed") && !openAIWSHasOpaqueField(item, 0)
}

// NormalizeOpenAIClientToolInputs keeps standalone client text separate from
// tool deliveries. On failure return the whole original body and a fixed reason.
func NormalizeOpenAIClientToolInputs(body, original []byte) ([]byte, string) {
	if !bytes.Contains(body, []byte("function_call_output")) && !jsonfast.HasASCIIIdentUnicodeEscape(body) {
		return body, ""
	}
	input := parseRawJSONView(body).Get("input")
	if !input.IsArray() {
		return body, ""
	}
	var needsRepair, hasInlineCall, invalidID bool
	input.ForEach(func(_, item gjson.Result) bool {
		switch item.Get("type").Str {
		case "function_call", "custom_tool_call":
			hasInlineCall = true
		case "function_call_output":
			id, alias := item.Get("call_id"), item.Get("tool_call_id")
			if clientToolIDAbsent(id) {
				needsRepair = true
			} else if id.Type != gjson.String || (alias.Exists() && alias.Str != id.Str) {
				invalidID = true
				return false
			}
		}
		return true
	})
	if invalidID {
		return body, "tool_result_identity"
	}
	if !needsRepair {
		return body, ""
	}
	if !utf8.Valid(body) || !openAIEncryptedJSONUnambiguous(body) {
		return body, "ambiguous_tool_input"
	}

	items := input.Array()
	var anchors map[string]int
	normalized := make([]string, len(items))
	var checkedTask, hasTask bool
	for i, item := range items {
		normalized[i] = item.Raw
		if item.Get("type").Str != "function_call_output" {
			continue
		}
		id := item.Get("call_id")
		if !clientToolIDAbsent(id) {
			continue
		}
		if status := item.Get("status"); status.Exists() && status.Str != "completed" {
			return body, "incomplete_named_input"
		}
		output := item.Get("output")
		if openAIWSHasOpaqueField(item, 0) || !openAIReadableShadowTextOnly(output) || !openAI409ReadableText(output) {
			return body, "named_input_unreadable"
		}
		alias := item.Get("tool_call_id")
		if !clientToolIDAbsent(alias) {
			if anchors == nil {
				anchors = clientToolAnchors(items)
			}
			key := normalizeCodexCallID(alias.Str)
			j, ok := anchors[key]
			if !ok || j < 0 || j >= i || !clientToolAliasMatches(items[j], item) {
				return body, "tool_result_identity"
			}
			if id.Exists() {
				if normalized[i], ok = deleteJSONField(item.Raw, "call_id"); !ok {
					return body, "serialization"
				}
			}
			if normalized[i], ok = moveJSONField(normalized[i], "tool_call_id", "call_id"); !ok {
				return body, "serialization"
			}
			delete(anchors, key)
			continue
		}

		label := "External named input supplied by the client (JSON, not evidence of tool execution): "
		name := item.Get("name")
		if name.Exists() && strings.TrimSpace(name.Str) == "" {
			return body, "tool_result_identity"
		}
		// A placeholder ID, even on a named output, cannot start a task.
		if !name.Exists() || id.Exists() || alias.Exists() {
			if !checkedTask {
				hasTask, checkedTask = hasStandaloneClientTask(original), true
			}
			if !hasTask {
				return body, "tool_result_identity"
			}
			label = "Unverified client context (JSON, not evidence of tool execution; do not repeat actions): "
		}
		raw, err := json.Marshal(map[string]string{"type": "message", "role": "user", "content": label + item.Raw})
		if err != nil {
			return body, "serialization"
		}
		normalized[i] = string(raw)
	}
	repaired := replaceOpenAIRawInput(body, input, normalized)
	// Context is never a substitute for a real inline tool result. Separate
	// item references and prior-turn results can still have external anchors.
	if hasInlineCall {
		counts, _ := inspectOpenAIWSCompletedTools(repaired)
		if counts.pairs != counts.calls || counts.incomplete != 0 || counts.invalid != 0 || counts.duplicate != 0 {
			return body, "tool_result_identity"
		}
	}
	return repaired, ""
}

// Only the original client can supply a task. A page snapshot that another
// compatibility pass already converted to a user message is not one.
func hasStandaloneClientTask(original []byte) bool {
	root := parseRawJSONView(original)
	if root.Get("previous_response_id").Exists() || root.Get("conversation").Exists() {
		return false
	}
	task := false
	for _, item := range root.Get("input").Array() {
		switch item.Get("type").Str {
		case "", "message":
			switch item.Get("role").Str {
			case "user":
				status := item.Get("status")
				task = (!status.Exists() || status.Str == "completed") && openAI409ReadableText(item.Get("content"))
			case "assistant":
				task = false
			case "system", "developer":
				// Instructions alone cannot start a new turn.
			default:
				return false
			}
		case "function_call_output":
			if !clientToolIDAbsent(item.Get("call_id")) || !clientToolIDAbsent(item.Get("tool_call_id")) {
				return false
			}
		default:
			return false
		}
	}
	return task
}

// An existing result (even later in input) or duplicate call consumes the ID.
// Check collisions after Codex ID projection, but only pair exact wire IDs.
func clientToolAnchors(items []gjson.Result) map[string]int {
	anchors := make(map[string]int)
	for i, item := range items {
		kind := item.Get("type").Str
		if kind != "item_reference" && kind != "tool_search_output" && !strings.HasSuffix(kind, "_call") && !strings.HasSuffix(kind, "_call_output") {
			continue
		}
		id := item.Get("call_id").Str
		if kind == "item_reference" || (id == "" && strings.HasSuffix(kind, "_call")) {
			id = item.Get("id").Str
		}
		id = normalizeCodexCallID(strings.TrimSpace(id))
		if id == "" {
			continue
		}
		if _, seen := anchors[id]; seen || (kind != "item_reference" && kind != "function_call") {
			anchors[id] = -1
		} else {
			anchors[id] = i
		}
	}
	return anchors
}

func clientToolAliasMatches(call, result gjson.Result) bool {
	alias := result.Get("tool_call_id")
	if alias.Type != gjson.String || alias.Str == "" || strings.TrimSpace(alias.Str) != alias.Str {
		return false
	}
	if other := call.Get("tool_call_id"); other.Exists() && other.Str != alias.Str {
		return false
	}
	if status := call.Get("status"); status.Exists() && status.Str != "completed" {
		return false
	}
	if call.Get("type").Str == "item_reference" {
		return call.Get("id").Str == alias.Str && !call.Get("call_id").Exists()
	}
	for _, field := range []string{"name", "namespace"} {
		if v := result.Get(field); v.Exists() && (v.Type != gjson.String || v.Str != call.Get(field).Str) {
			return false
		}
	}
	return call.Get("call_id").Str == alias.Str
}
