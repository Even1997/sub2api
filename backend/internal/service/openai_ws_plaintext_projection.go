package service

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/jsonfast"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// Minted only by the HTTP bridge from its reconstructed current-turn input,
// before request builders. It is neither a retry grant nor portable ownership.
type openAIWSPlaintextProjectionKey struct{}

// The previous accepted input ends before the assistant's delivered output.
// Only the live OAuth bridge can establish this boundary for its next turn.
type openAIWSOAuthPriorInputKey struct{}

type openAIWSOAuthPrior struct {
	inputCount int
	delivered  []json.RawMessage
}

// Repeat only the deterministic item transformations from parseClientPayload.
// Never authorize dropped results, truncated text or a replacement prompt.
func (p openAIWSOAuthPrior) normalizeDelta(source []byte, account *Account) ([]byte, error) {
	if !openAIEncryptedJSONUnambiguous(source) || !gjson.GetBytes(source, "input").Exists() {
		return nil, errors.New("ambiguous bridge delta")
	}
	body, _, err := normalizeOpenAIOAuthResponsesCompatibilityBody(source)
	if err != nil {
		return nil, err
	}
	body, _, _, err = aliasOpenAIOAuthReservedToolNamesBody(body)
	if err != nil {
		return nil, err
	}
	if isOpenAIResponsesLiteWebSocketPayload(body) {
		body, _, err = normalizeOpenAIResponsesLitePayloadForAccount(body, account)
		if err != nil {
			return nil, err
		}
	}
	return normalizeOpenAIWSOAuthInput(body, p.delivered)
}

// Derive the same representation from the original frame and the ingress
// payload. Never infer a call from the result itself or from the final request.
func normalizeOpenAIWSOAuthInput(body []byte, delivered []json.RawMessage) ([]byte, error) {
	input := parseRawJSONView(body).Get("input")
	if input.Type == gjson.String {
		return sjson.SetRawBytes(body, "input", []byte(`[{"type":"message","role":"user","content":`+input.Raw+`}]`))
	}
	if !input.IsArray() || (!strings.Contains(input.Raw, "call_output") && !jsonfast.HasASCIIIdentUnicodeEscape(body)) {
		return body, nil
	}
	custom := make(map[string]bool)
	issued := make(map[string]string)
	functions := make(map[string]gjson.Result)
	for _, raw := range delivered {
		item := parseRawJSONView(raw)
		kind, id := item.Get("type").Str, item.Get("call_id").Str
		if kind == "custom_tool_call" {
			custom[id] = true
		} else if kind == "function_call" {
			functions[id] = item
		}
		if kind == "function_call" || kind == "custom_tool_call" {
			pair := codexToolPairID(kind, id)
			if _, exists := issued[pair]; exists {
				return nil, errors.New("ambiguous delivered tool alias")
			}
			issued[pair] = id
		}
	}
	var repaired bytes.Buffer
	start := 0
	for _, item := range input.Array() {
		id := item.Get("call_id")
		kind := item.Get("type")
		if kind.Str == "function_call_output" && clientToolIDAbsent(id) {
			alias, name := item.Get("tool_call_id"), item.Get("name").Str
			retained := (name == "create_thread" || name == "send_message_to_thread") && item.Get("retain_across_windows").Type == gjson.True
			switch {
			case alias.Str != "" && clientToolAliasMatches(functions[alias.Str], item):
				raw, err := sjson.Delete(item.Raw, "call_id")
				raw, ok := moveJSONField(raw, "tool_call_id", "call_id")
				if err != nil || !ok {
					return nil, errors.New("invalid bridge tool identity")
				}
				repaired.Write(body[start:item.Index])
				repaired.WriteString(raw)
				start = item.Index + len(item.Raw)
			case (!id.Exists() || retained) && !alias.Exists() && strings.TrimSpace(name) != "" &&
				IsOpenAIStandaloneClientContext(item) && openAIReadableShadowTextOnly(item.Get("output")) && openAI409ReadableText(item.Get("output")):
				// A named client input is data, never proof of a tool result.
				// Leave every real pair for the independent delivery check.
				raw, _ := json.Marshal(map[string]string{"type": "message", "role": "user", "content": "External named input supplied by the client (JSON, not evidence of tool execution): " + item.Raw})
				repaired.Write(body[start:item.Index])
				repaired.Write(raw)
				start = item.Index + len(item.Raw)
			}
			continue
		}
		if id.Type != gjson.String || strings.TrimSpace(id.Str) == "" {
			continue
		}
		switch kind.Str {
		case "custom_tool_call":
			custom[id.Str] = true
		case "function_call_output", "custom_tool_call_output":
			// Invert only the exact call_ <-> fc_/ctc_ spelling of a
			// unique call delivered by this bridge.
			prefix := openAIResponsesToolCallIDPrefix(kind.Str) + "_"
			pair := codexToolPairID(kind.Str, id.Str)
			original := issued[pair]
			legacy := "call_" + strings.TrimPrefix(pair, prefix)
			if len(pair) > len(prefix) && strings.HasPrefix(pair, prefix) && ((original == legacy && id.Str == pair) || (original == pair && id.Str == legacy)) {
				if item.Get("tool_call_id").Exists() {
					return nil, errors.New("conflicting bridge result identity")
				}
				encoded, _ := json.Marshal(original)
				repaired.Write(body[start:id.Index])
				repaired.Write(encoded)
				start = id.Index + len(id.Raw)
			} else if kind.Str == "function_call_output" && custom[id.Str] {
				repaired.Write(body[start:kind.Index])
				repaired.WriteString(`"custom_tool_call_output"`)
				start = kind.Index + len(kind.Raw)
			}
		}
	}
	if start == 0 {
		return body, nil
	}
	if !jsonfast.HasUniqueKeys(body, 10000) {
		return nil, errors.New("ambiguous custom_tool_call history")
	}
	repaired.Write(body[start:])
	fixed, _, err := sanitizeOpenAIResponsesInputItemIDs(repaired.Bytes())
	return fixed, err
}

// Search and MCP outputs have no function fingerprint. Match them exclusively
// to calls in the previous response delivered on this live bridge.
func (p openAIWSOAuthPrior) matchesToolResults(history []gjson.Result) bool {
	end := p.inputCount + len(p.delivered)
	if p.inputCount < 0 || end > len(history) {
		return false
	}
	pending := make(map[string]string)
	for _, item := range history[p.inputCount:end] {
		kind := item.Get("type").String()
		if kind != "tool_search_call" && kind != "mcp_tool_call" {
			continue
		}
		id := item.Get("call_id")
		if id.Type != gjson.String || strings.TrimSpace(id.String()) == "" || pending[id.String()] != "" {
			return false
		}
		if status := item.Get("status"); status.Exists() && status.String() != "completed" {
			return false
		}
		if kind == "tool_search_call" {
			pending[id.String()] = "tool_search_output"
		} else {
			pending[id.String()] = "mcp_tool_call_output"
		}
	}
	for _, item := range history[end:] {
		switch kind := item.Get("type").String(); kind {
		case "tool_search_call", "mcp_tool_call", "function_call", "custom_tool_call":
			return false
		case "tool_search_output", "mcp_tool_call_output":
			id := item.Get("call_id")
			if id.Type != gjson.String || pending[id.String()] != kind {
				return false
			}
			if status := item.Get("status"); status.Exists() && status.String() != "completed" {
				return false
			}
			if (kind == "tool_search_output" && !item.Get("tools").IsArray()) ||
				(kind == "mcp_tool_call_output" && item.Get("output").Type == gjson.Null) {
				return false
			}
			delete(pending, id.String())
		}
	}
	return len(pending) == 0
}

type openAIWSPlaintextProjection struct {
	anchor                                       openAIWSBridgeResponseAnchor
	accountID                                    int64
	previous                                     string
	sourceInput, sourceControls, input, controls [32]byte
	history                                      []byte
}

// Exact completed response and principal whose history this bridge holds.
type openAIWSBridgeResponseAnchor struct {
	response, model, session  string
	account, key, user, group int64
	config                    [32]byte
}

func openAIWSBridgeAnchor(request *openAIAgentRecoveryRequest, account *Account, response string) openAIWSBridgeResponseAnchor {
	return openAIWSBridgeResponseAnchor{response: response, model: request.model, session: request.session,
		account: account.ID, key: request.keyID, user: request.userID, group: request.groupID,
		config: openAIAgentRecoveryConfig(account, request.model)}
}

// This proof never leaves the active manager or authorizes another account.
type openAIWSDeliveredTool struct {
	fingerprint string
	accountID   int64
	config      [32]byte
	conflicted  bool
}
