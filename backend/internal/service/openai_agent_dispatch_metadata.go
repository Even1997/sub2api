package service

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const dispatchOutputMetadata = "internal_chat_message_metadata_passthrough"

// The client round-trips an output-only field which the native OAuth adapter
// must remove (#7066). Freeze a second, narrowly defined expectation at intake,
// never from the builder's result. Neither snapshot retains request content.
type openAIDispatchMetadataProjection struct {
	dispatch *openAIAgentDispatch
	items    [][32]byte
}

func (r *openAIAgentRecoveryRequest) freezeDispatchMetadata(c *gin.Context, body []byte) *openAIDispatchMetadataProjection {
	if !r.protectsDispatch() || r.disallowLearning || r.previousResponseID != "" || r.httpRepair != nil ||
		c == nil || c.Request == nil || c.Request.Method != http.MethodPost || GetOpenAIClientTransport(c) != OpenAIClientTransportHTTP ||
		!bytes.Contains(body, []byte(dispatchOutputMetadata)) || openAI409HasProviderState(body) {
		return nil
	}
	// The caller has already rejected ambiguous JSON. Match direct input items
	// only. Do not walk into arguments, output, content, or an encrypted envelope.
	raw := gjson.GetBytes(body, "input")
	if !raw.IsArray() {
		return nil
	}
	var projected bytes.Buffer
	from := 0
	ok := true
	raw.ForEach(func(_, v gjson.Result) bool {
		if !v.IsObject() || !v.Get(dispatchOutputMetadata).Exists() {
			return true
		}
		var fields map[string]json.RawMessage
		if json.Unmarshal([]byte(v.Raw), &fields) != nil {
			ok = false
			return false
		}
		if _, exists := fields[dispatchOutputMetadata]; !exists {
			ok = false
			return false
		}
		delete(fields, dispatchOutputMetadata)
		replacement, err := json.Marshal(fields)
		start := v.Index - raw.Index
		if err != nil || start < from || start+len(v.Raw) > len(raw.Raw) {
			ok = false
			return false
		}
		if from == 0 {
			projected.Grow(len(raw.Raw) + 10)
			_, _ = projected.WriteString(`{"input":`)
		}
		_, _ = projected.WriteString(raw.Raw[from:start])
		_, _ = projected.Write(replacement)
		from = start + len(v.Raw)
		return true
	})
	if !ok || from == 0 {
		return nil
	}
	_, _ = projected.WriteString(raw.Raw[from:])
	_ = projected.WriteByte('}')
	expect := inspectOpenAIAgentDispatch(projected.Bytes())
	if expect == nil || expect.invalid || expect.agents != r.dispatch.agents || expect.boundary != r.dispatch.boundary || expect.older != r.dispatch.older ||
		expect.encrypted != r.dispatch.encrypted || len(expect.sequence) != len(r.dispatch.sequence) {
		return nil
	}
	items := openAIAgentRecoveryItemDigests(projected.Bytes())
	if len(items) != len(r.items) {
		return nil
	}
	if slices.Equal(expect.sequence, r.dispatch.sequence) && slices.Equal(items, r.items) {
		return nil
	}
	expect.enforce = true
	return &openAIDispatchMetadataProjection{dispatch: expect, items: items}
}

// Observe BOTH representations under the original principal. Changing or
// deleting the metadata must not suppress a known owner, pending or failed
// delivery. The existing lookup and actual-send checks apply to the union.
func (r *openAIAgentRecoveryRequest) dispatchOwnerItems() [][32]byte {
	if r.dispatchMetadata == nil {
		return r.items
	}
	items := slices.Clone(r.items)
	seen := make(map[[32]byte]bool, len(items))
	for _, item := range items {
		seen[item] = true
	}
	for _, item := range r.dispatchMetadata.items {
		if !seen[item] {
			items = append(items, item)
			seen[item] = true
		}
	}
	return items
}

// Only bind completed inputs actually sent, never read-only lookup aliases.
func (r *openAIAgentRecoveryRequest) consumedDispatchKeys() [][32]byte {
	if r.dispatchMetadata == nil {
		return r.keys
	}
	keys := make([][32]byte, 0, len(r.items))
	for _, item := range r.items {
		keys = append(keys, r.itemKey(item))
	}
	return keys
}

// Called on a per-attempt copy immediately after the original input and
// controls were verified, before any HTTP/account transformations. API keys,
// WebSockets, compact and non-native paths keep their original expectation.
func (r *openAIAgentRecoveryRequest) selectDispatchMetadata(c *gin.Context, a *Account, body []byte) error {
	p := r.dispatchMetadata
	if p == nil || !r.protectsDispatch() || a == nil || a.ID <= 0 || !a.IsOpenAIOAuth() || !a.UsesOpenAICodexProtocol() ||
		c == nil || c.Request == nil || c.Request.Method != http.MethodPost || GetOpenAIClientTransport(c) != OpenAIClientTransportHTTP {
		return nil
	}
	if r.metadataAccountID != 0 || !r.dispatch.intact(body) || !slices.Equal(openAIAgentRecoveryItemDigests(body), r.items) {
		return r.dispatch.refuse()
	}
	r.metadataAccountID = a.ID
	r.dispatch = p.dispatch
	r.items = p.items
	return nil
}
