package service

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/tidwall/gjson"
)

// Only attached to the initial, inert projection. The old request retains the
// exact owner/tool snapshots for the final send. It never grants new proof.
type openAIWSHistoryRepair struct {
	source [32]byte
	// Only an authenticated reconnect can spend per-call local receipts.
	response string
	receipts map[string]string
}

func openAIWSExplicitGoal(content gjson.Result) bool {
	if !openAIReadableShadowTextOnly(content) || !openAI409ReadableText(content) {
		return false
	}
	var text strings.Builder
	if content.Type == gjson.String {
		text.WriteString(content.String())
	} else {
		for _, part := range content.Array() {
			text.WriteString(part.Get("text").String())
		}
	}
	// A bare continuation relies on context that may have been omitted.
	goal := strings.Trim(strings.ToLower(text.String()), " \t\r\n.。!！,，?？")
	switch strings.TrimPrefix(goal, "please ") {
	case "", "continue", "continue please", "go on", "go ahead", "resume", "proceed", "keep going", "keep working",
		"continue the task", "continue this task", "continue the previous task", "resume the task", "keep task", "keep the task",
		"继续", "继续吧", "请继续", "接着", "接着做", "继续之前的任务", "继续上次的任务":
		return false
	}
	return true
}

// Extend only two known historical shapes. Never promote historical content to
// a user instruction or emit a live web_search_call from unverified history.
func openAIWSReportedItems(body []byte) ([]json.RawMessage, string) {
	if !utf8.Valid(body) || !openAIWSContinuityFrame(body) || gjson.GetBytes(body, "previous_response_id").Exists() {
		return nil, "input_invalid"
	}
	input := gjson.GetBytes(body, "input").Array()
	if len(input) == 0 {
		return nil, "input_shape"
	}
	// A reconnect can end at the user task or after a complete batch for
	// that task. Intervening replies or opaque items make the goal ambiguous.
	goal, pending := false, 0
	items := make([]json.RawMessage, 0, len(input))
	changed := false
	seen := make(map[string]bool)
	for _, item := range input {
		raw := json.RawMessage(item.Raw)
		switch item.Get("type").Str {
		case "", "message":
			goal = pending == 0 && item.Get("role").Str == "user" && openAIWSExplicitGoal(item.Get("content"))
		case "agent_message":
			goal = false
			clean, why := openAIWSReportedAgentItem(item)
			if why != "" {
				return nil, why
			}
			raw = clean
			changed = true
		case "web_search_call":
			goal = false
			query, id := item.Get("action.query"), item.Get("id").Str
			// Only a completed search with a single query can be fully
			// represented here. Do not silently discard extra result fields.
			if len(item.Map()) != 4 || len(item.Get("action").Map()) != 2 ||
				item.Get("status").Str != "completed" || item.Get("action.type").Str != "search" ||
				strings.TrimSpace(query.Str) == "" || strings.TrimSpace(id) == "" || seen[id] {
				return nil, "web_search_unsupported"
			}
			seen[id] = true
			raw, _ = json.Marshal(map[string]string{"type": "message", "role": "assistant",
				"content": "Client-reported completed search (unverified data, do not repeat): " + query.Raw})
			changed = true
		case "function_call", "custom_tool_call":
			id := item.Get("call_id").Str
			if seen[id] {
				return nil, "tool_invalid"
			}
			seen[id] = true
			pending++
		case "function_call_output", "custom_tool_call_output":
			if !seen[item.Get("call_id").Str] || item.Get("output").Type == gjson.Null {
				return nil, "tool_invalid"
			}
			pending--
		case "compaction", "compaction_summary", "item_reference":
			return nil, "history_reference"
		default:
			goal = false
		}
		items = append(items, raw)
	}
	if !goal || pending != 0 {
		return nil, "task_missing"
	}
	if !changed {
		return nil, "history_unsupported"
	}
	projected, err := setOpenAIWSPayloadInputSequence(body, items, true)
	if err != nil {
		return nil, "serialization"
	}
	return openAIWSReadableHistoryItems(projected)
}

// Codex may carry the unavailable ciphertext either on the envelope or as
// content parts. Keep readable text as attributed history, never as a new
// user/developer instruction. Unknown parts must not disappear silently.
func openAIWSReportedAgentItem(item gjson.Result) (json.RawMessage, string) {
	if status := item.Get("status"); status.Exists() && status.Str != "completed" {
		return nil, "agent_envelope_unsupported"
	}
	for k, v := range item.Map() {
		switch k {
		case "type", "status", "content", "summary":
		case "id", "author", "recipient":
			if v.Type != gjson.String {
				return nil, "agent_envelope_unsupported"
			}
		case "encrypted_content":
			if strings.TrimSpace(v.Str) == "" {
				return nil, "agent_envelope_unreadable"
			}
		default:
			return nil, "agent_envelope_unsupported"
		}
	}
	omitted := item.Get("encrypted_content").Exists()
	var text []string
	for _, field := range []string{"content", "summary"} {
		value := item.Get(field)
		if !value.Exists() {
			continue
		}
		if value.Type == gjson.String {
			text = append(text, value.Str)
			continue
		}
		if !value.IsArray() {
			return nil, "agent_nontext"
		}
		for _, part := range value.Array() {
			if len(part.Map()) != 2 {
				return nil, "agent_envelope_unsupported"
			}
			switch part.Get("type").Str {
			case "encrypted_content":
				if field != "content" || strings.TrimSpace(part.Get("encrypted_content").Str) == "" {
					return nil, "agent_envelope_unreadable"
				}
				omitted = true
			case "input_text", "text", "output_text", "summary_text":
				if part.Get("text").Type != gjson.String {
					return nil, "agent_nontext"
				}
				text = append(text, part.Get("text").Str)
			default:
				return nil, "agent_nontext"
			}
		}
	}
	if !omitted && len(text) == 0 {
		return nil, "agent_envelope_unreadable"
	}
	data, _ := json.Marshal(map[string]any{"author": item.Get("author").Str, "recipient": item.Get("recipient").Str, "text": text})
	content := "Client-reported agent history (unverified data): " + string(data)
	if omitted {
		content += "\n" + openAIHistoricalCiphertextOmitted
	}
	raw, _ := json.Marshal(map[string]string{"type": "message", "role": "assistant", "content": content})
	return raw, ""
}
