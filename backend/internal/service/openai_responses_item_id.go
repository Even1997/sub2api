package service

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/jsonfast"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

func openAIResponsesInputItemIDPrefix(itemType string) (string, bool) {
	switch strings.TrimSpace(itemType) {
	case "message":
		return "msg", true
	case "reasoning":
		return "rs", true
	case "web_search_call":
		return "ws", true
	case "custom_tool_call":
		return openAIResponsesToolCallIDPrefix(itemType), true
	case "tool_search_call":
		return openAIResponsesToolCallIDPrefix(itemType), true
	case "custom_tool_call_output":
		// Although custom calls use ctc IDs, OpenAI validates replayed custom
		// call output item IDs against the generic fc namespace.
		return "fc", true
	default:
		if isCodexToolCallInputType(itemType) {
			return openAIResponsesToolCallIDPrefix(itemType), true
		}
		return "", false
	}
}

func openAIResponsesToolCallIDPrefix(itemType string) string {
	switch strings.TrimSpace(itemType) {
	case "custom_tool_call", "custom_tool_call_output":
		return "ctc"
	case "tool_search_call", "tool_search_output":
		return "tsc"
	default:
		return "fc"
	}
}

// Invalid replayed IDs are removed rather than rewritten because a fabricated
// ID may point at a different upstream object.
func shouldStripOpenAIResponsesInputItemID(itemType, id string) bool {
	prefix, constrained := openAIResponsesInputItemIDPrefix(itemType)
	if !constrained {
		return false
	}
	return id == "" || !strings.HasPrefix(id, prefix)
}

func shouldStripOpenAIResponsesNonPairCallID(itemType string) bool {
	switch strings.TrimSpace(itemType) {
	case "message", "reasoning", "image_generation_call":
		return true
	default:
		return false
	}
}

func sanitizeOpenAIResponsesInputItemIDs(body []byte) ([]byte, bool, error) {
	// Escaped keys need the full parser; absent ID keys cannot require stripping.
	hasASCIIEscape := jsonfast.HasASCIIIdentUnicodeEscape(body)
	if !hasASCIIEscape && !bytes.Contains(body, []byte(`"id"`)) && !bytes.Contains(body, []byte(`"call_id"`)) {
		return body, false, nil
	}

	// Fast zero-allocation single-pass check: stream directly into "input" items
	// without first skipping the whole array or allocating per-item strings.
	hasInput := false
	inputNotArray := false
	arrOK := true
	needsStrip := false
	topOK := jsonfast.StreamObjectFields(body, func(key, quoted []byte, needsDecode bool, valStart int) (int, bool) {
		if !jsonfast.KeyEquals(key, quoted, needsDecode, "input") {
			return 0, true
		}
		hasInput = true
		if valStart >= len(body) || body[valStart] != '[' {
			inputNotArray = true
			return 0, false
		}
		_, ok := jsonfast.StreamArrayItemsFrom(body, valStart, func(itemStart int) (int, bool) {
			if itemStart >= len(body) || body[itemStart] != '{' {
				return 0, true
			}
			var typeRaw, idRaw []byte
			var hasType, hasID, hasCallID bool
			itemEnd, objOK := jsonfast.ScanObjectFieldsFrom(body, itemStart, func(k, q []byte, nd bool, s, e int) bool {
				switch {
				case !hasType && jsonfast.KeyEquals(k, q, nd, "type"):
					typeRaw, hasType = body[s:e], true
				case !hasID && jsonfast.KeyEquals(k, q, nd, "id"):
					idRaw, hasID = body[s:e], true
				case !hasCallID && jsonfast.KeyEquals(k, q, nd, "call_id"):
					hasCallID = true
				}
				return true
			})
			if !objOK {
				return 0, true
			}
			if !hasType || (!hasID && !hasCallID) {
				return itemEnd, true
			}
			itemType, ok := jsonfast.StringValueView(typeRaw)
			if !ok {
				return itemEnd, true
			}
			trimmedItemType := strings.TrimSpace(itemType)
			if hasCallID && shouldStripOpenAIResponsesNonPairCallID(trimmedItemType) {
				needsStrip = true
				return 0, false
			}
			if hasID && len(idRaw) >= 2 && idRaw[0] == '"' {
				if idVal, ok := jsonfast.StringValueView(idRaw); ok && shouldStripOpenAIResponsesInputItemID(trimmedItemType, idVal) {
					needsStrip = true
					return 0, false
				}
			}
			return itemEnd, true
		})
		arrOK = ok
		return 0, false
	})
	if topOK {
		if !hasInput || inputNotArray {
			return body, false, nil
		}
		if arrOK && !needsStrip {
			return body, false, nil
		}
	}

	input := parseRawJSONView(body).Get("input")
	if !input.IsArray() {
		return body, false, nil
	}

	type inputItem struct {
		raw         string
		stripID     bool
		stripCallID bool
	}

	items := make([]inputItem, 0)
	input.ForEach(func(_, item gjson.Result) bool {
		parsed := inputItem{raw: item.Raw}
		if item.IsObject() {
			itemType := item.Get("type")
			id := item.Get("id")
			trimmedItemType := strings.TrimSpace(itemType.String())
			parsed.stripCallID = item.Get("call_id").Exists() && shouldStripOpenAIResponsesNonPairCallID(trimmedItemType)
			if id.Type == gjson.String {
				parsed.stripID = shouldStripOpenAIResponsesInputItemID(trimmedItemType, id.String())
			}
		}
		items = append(items, parsed)
		return true
	})
	hasSanitization := false
	for _, item := range items {
		if item.stripID || item.stripCallID {
			hasSanitization = true
			break
		}
	}
	if !hasSanitization {
		return body, false, nil
	}

	rebuiltItems := make([]string, 0, len(items))
	for index, item := range items {
		if !item.stripID && !item.stripCallID {
			rebuiltItems = append(rebuiltItems, item.raw)
			continue
		}
		itemBody := []byte(item.raw)
		if item.stripID {
			var err error
			itemBody, err = sjson.DeleteBytes(itemBody, "id")
			if err != nil {
				return nil, false, fmt.Errorf("delete input.%d.id: %w", index, err)
			}
		}
		if item.stripCallID {
			var err error
			itemBody, err = sjson.DeleteBytes(itemBody, "call_id")
			if err != nil {
				return nil, false, fmt.Errorf("delete input.%d.call_id: %w", index, err)
			}
		}
		rebuiltItems = append(rebuiltItems, string(itemBody))
	}
	return replaceOpenAIRawInput(body, input, rebuiltItems), true, nil
}
