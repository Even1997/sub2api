package handler

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"unsafe"

	"github.com/Wei-Shaw/sub2api/internal/pkg/jsonfast"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// Codex Desktop sends page snapshots and other named context as tool output
// without a model call. Keep their text as user input before tool validation,
// including when replaying tool history.
// Unrecognized outputs and items carrying a call identity remain untouched.
func normalizeCodexPageContext(body []byte) ([]byte, bool) {
	hasASCIIEscape := jsonfast.HasASCIIIdentUnicodeEscape(body)
	if !hasASCIIEscape &&
		(!bytes.Contains(body, []byte("function_call_output")) ||
			!bytes.Contains(body, []byte("namespace")) ||
			!bytes.Contains(body, []byte("agent"))) {
		return body, false
	}
	var inputStart, inputEnd int
	hasInput := false
	hasPrev := false
	prevInvalid := false
	hasContext := false
	ok := jsonfast.StreamObjectFields(body, func(key, quoted []byte, needsDecode bool, valStart int) (int, bool) {
		if !hasPrev && jsonfast.KeyEquals(key, quoted, needsDecode, "previous_response_id") {
			hasPrev = true
			if valStart >= len(body) || body[valStart] != '"' {
				prevInvalid = true
				return 0, false
			}
			return 0, true
		}
		if !hasInput && jsonfast.KeyEquals(key, quoted, needsDecode, "input") {
			hasInput = true
			if valStart >= len(body) || body[valStart] != '[' {
				return 0, false
			}
			inputStart = valStart
			endPos, arrOK := jsonfast.StreamArrayItemsFrom(body, valStart, func(itemStart int) (int, bool) {
				if itemStart >= len(body) || body[itemStart] != '{' {
					return 0, true
				}
				var typeOK, nsOK, seenType, seenNS bool
				itemEnd, objOK := jsonfast.ScanObjectFieldsFrom(body, itemStart, func(ik, iq []byte, iNeeds bool, vs, ve int) bool {
					if !seenType && jsonfast.KeyEquals(ik, iq, iNeeds, "type") {
						seenType = true
						typeOK = jsonfast.StringValueEquals(body[vs:ve], "function_call_output")
					} else if !seenNS && jsonfast.KeyEquals(ik, iq, iNeeds, "namespace") {
						seenNS = true
						nsOK = jsonfast.StringValueEquals(body[vs:ve], "agent")
					}
					return true
				})
				if !objOK {
					return 0, true
				}
				if !typeOK || !nsOK {
					return itemEnd, true
				}
				itemBytes := body[itemStart:itemEnd]
				item := gjson.Parse(unsafe.String(unsafe.SliceData(itemBytes), len(itemBytes)))
				if isCodexDesktopContext(item) {
					hasContext = true
					return 0, false
				}
				return itemEnd, true
			})
			if !arrOK {
				return 0, false
			}
			if endPos > valStart {
				inputEnd = endPos
				return endPos, true
			}
			endPos, skipped := jsonfast.SkipValueAt(body, valStart)
			if !skipped {
				return 0, false
			}
			inputEnd = endPos
			return endPos, true
		}
		return 0, true
	})
	if !ok || prevInvalid || !hasInput || !hasContext || inputEnd <= inputStart || !hasUniqueJSONMembers(body) {
		return body, false
	}
	inputRaw := body[inputStart:inputEnd]
	input := gjson.Parse(unsafe.String(unsafe.SliceData(inputRaw), len(inputRaw)))
	var items []json.RawMessage
	changed := false
	input.ForEach(func(_, item gjson.Result) bool {
		if !isCodexDesktopContext(item) {
			items = append(items, json.RawMessage(item.Raw))
			return true
		}
		name, output := item.Get("name").String(), item.Get("output").String()
		padding := ""
		if strings.HasPrefix(name, "codex_apps_") {
			padding = "\n" // Preserve the existing page snapshot format.
		}
		message, err := json.Marshal(map[string]any{
			"type": "message",
			"role": "user",
			"content": []any{map[string]any{
				"type": "input_text",
				"text": "<external_" + name + ">" + padding + output + padding + "</external_" + name + ">",
			}},
		})
		if err != nil {
			items = append(items, json.RawMessage(item.Raw))
			return true
		}
		items = append(items, message)
		changed = true
		return true
	})
	if !changed {
		return body, false
	}
	// Raw input items and the untouched request fields keep their exact numbers.
	normalized, err := sjson.SetBytes(body, "input", items)
	if err != nil {
		return body, false
	}
	return normalized, true
}

func isCodexDesktopContext(item gjson.Result) bool {
	if item.Get("type").String() != "function_call_output" || item.Get("namespace").String() != "agent" {
		return false
	}
	for _, field := range []string{"call_id", "tool_call_id"} {
		id := item.Get(field)
		if id.Exists() && (id.Type != gjson.String || strings.TrimSpace(id.String()) != "") {
			return false
		}
	}
	output := item.Get("output")
	if output.Type != gjson.String {
		return false
	}
	name := item.Get("name").String()
	// Codex can emit an empty untrusted fragment or a whitespace-only plan.
	switch name {
	case "untrusted_content":
		return true
	case "proposed_plan":
		return output.String() != ""
	case "browser_info", "browser_tabs", "terminal_info", "goal_objective", "untrusted_context", "ide_context":
		return strings.TrimSpace(output.String()) != ""
	case "codex_apps_open_page":
		return validCodexPageSnapshot(output.String())
	}
	const prefix = "codex_apps_selected_page_part_"
	if !strings.HasPrefix(name, prefix) {
		return false
	}
	part, total, ok := strings.Cut(strings.TrimPrefix(name, prefix), "_of_")
	if !ok {
		return false
	}
	partNumber, partErr := strconv.Atoi(part)
	totalNumber, totalErr := strconv.Atoi(total)
	if partErr != nil || totalErr != nil || partNumber < 1 || partNumber > totalNumber ||
		strconv.Itoa(partNumber) != part || strconv.Itoa(totalNumber) != total {
		return false
	}
	// Snapshot parts may split a JSON document, so validate the matching envelope
	// rather than requiring each part to be independently valid JSON.
	header, snapshot, hasNewline := strings.Cut(output.String(), "\n")
	wantHeader := "Companion Page snapshot part " + part + " of " + total + ":"
	return hasNewline && strings.TrimSuffix(header, "\r") == wantHeader && strings.TrimSpace(snapshot) != "" &&
		(totalNumber > 1 || validCodexPageSnapshot(snapshot))
}

func validCodexPageSnapshot(text string) bool {
	if !hasUniqueJSONMembers([]byte(text)) {
		return false
	}
	var snapshot map[string]json.RawMessage
	if json.Unmarshal([]byte(text), &snapshot) != nil {
		return false
	}
	id, exists := snapshot["page_id"]
	if !exists {
		return false
	}
	if bytes.Equal(bytes.TrimSpace(id), []byte("null")) {
		return true
	}
	var value string
	return json.Unmarshal(id, &value) == nil && strings.TrimSpace(value) != ""
}
