//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIClientToolInputs(t *testing.T) {
	const task = `{"role":"user","content":"continue the current task"}`
	const call = `{"type":"function_call","name":"lookup","call_id":"call_1","arguments":"{}"}`
	const alias = `{"type":"function_call_output","tool_call_id":"call_1","output":"done","n":9007199254740993}`
	const named = `{"type":"function_call_output","name":"future_client_context","output":[{"type":"input_text","text":"client snapshot"}],"n":9007199254740993}`
	const anon = `{"type":"function_call_output","output":"prior result"}`
	wrap := func(input string) []byte {
		return []byte(`{"model":"gpt-5","input":[` + input + `],"metadata":{"n":9007199254740993}}`)
	}

	t.Run("paired history needs no rewrite", func(t *testing.T) {
		body := wrap(call + `,{"type":"function_call_output","call_id":"call_1","output":"original"}`)
		got, reason := NormalizeOpenAIClientToolInputs(body, body)
		require.Empty(t, reason)
		require.Same(t, &body[0], &got[0])
	})

	t.Run("separate context and real tools", func(t *testing.T) {
		body := wrap(named + "," + call + "," + alias + "," + task)
		got, reason := NormalizeOpenAIClientToolInputs(body, body)
		require.Empty(t, reason)
		require.Equal(t, "user", gjson.GetBytes(got, "input.0.role").String())
		require.Contains(t, gjson.GetBytes(got, "input.0.content").String(), named)
		require.Equal(t, call, gjson.GetBytes(got, "input.1").Raw)
		require.JSONEq(t, `{"type":"function_call_output","call_id":"call_1","output":"done","n":9007199254740993}`, gjson.GetBytes(got, "input.2").Raw)
		require.Equal(t, "9007199254740993", gjson.GetBytes(got, "input.2.n").Raw)
		require.Equal(t, "9007199254740993", gjson.GetBytes(got, "metadata.n").Raw)
		require.Equal(t, task, gjson.GetBytes(got, "input.3").Raw)
		again, reason := NormalizeOpenAIClientToolInputs(got, got)
		require.Empty(t, reason)
		require.Same(t, &got[0], &again[0])
	})

	t.Run("unverified context requires original user task", func(t *testing.T) {
		body := wrap(anon + "," + task)
		got, reason := NormalizeOpenAIClientToolInputs(body, body)
		require.Empty(t, reason)
		require.Contains(t, gjson.GetBytes(got, "input.0.content").String(), "Unverified client context")
		require.Contains(t, gjson.GetBytes(got, "input.0.content").String(), "prior result")
		require.False(t, gjson.GetBytes(got, "input.0.call_id").Exists())
		require.Equal(t, task, gjson.GetBytes(got, "input.1").Raw)
		_, reason = NormalizeOpenAIClientToolInputs(body, wrap(anon+","+named))
		require.NotEmpty(t, reason)
	})

	t.Run("only a previous reference can supply the alias", func(t *testing.T) {
		body := wrap(`{"type":"item_reference","id":"call_1"},` + alias)
		got, reason := NormalizeOpenAIClientToolInputs(body, body)
		require.Empty(t, reason)
		require.Equal(t, "call_1", gjson.GetBytes(got, "input.1.call_id").Str)
		require.False(t, gjson.GetBytes(got, "input.1.tool_call_id").Exists())
	})

	t.Run("blank placeholder with an unambiguous alias", func(t *testing.T) {
		body := wrap(call + `,{"type":"function_call_output","call_id":"","tool_call_id":"call_1","output":"done"}`)
		got, reason := NormalizeOpenAIClientToolInputs(body, body)
		require.Empty(t, reason)
		require.Equal(t, "call_1", gjson.GetBytes(got, "input.1.call_id").Str)
		require.False(t, gjson.GetBytes(got, "input.1.tool_call_id").Exists())
	})

	for name, input := range map[string]string{
		"no task":                        anon,
		"no user task":                   anon + `,{"role":"developer","content":"system instructions"}`,
		"already answered":               task + `,{"role":"assistant","content":"done"},` + anon,
		"no readable task":               anon + `,{"role":"user","content":" "}`,
		"tool message is not a task":     task + `,{"role":"tool","content":"done"},` + anon,
		"empty user message with status": anon + `,{"role":"user","status":"in_progress","content":"partial"}`,
		"task with unrelated call":       call + "," + anon + "," + task,
		"missing result for inline call": call + `,{"type":"function_call_output","name":"lookup","output":"x"}`,
		"pending inline call":            `{"type":"function_call","status":"in_progress","call_id":"call_1"},` + named,
		"namespace conflict":             call + `,{"type":"function_call_output","namespace":"other","tool_call_id":"call_1","output":"x"}`,
		"call identity conflict":         `{"type":"function_call","call_id":"call_1","tool_call_id":"different"},` + alias,
		"builtin conflict":               call + `,{"type":"computer_call","call_id":"call_1"},` + alias,
		"codex ID collision":             call + `,{"type":"function_call","call_id":"fc_1"},` + alias,
		"padded alias":                   `{"type":"function_call","call_id":" call_1 "},{"type":"function_call_output","tool_call_id":" call_1 ","output":"x"}`,
		"non-string alias":               call + `,{"type":"function_call_output","tool_call_id":1,"output":"x"}`,
		"unmatched named alias":          `{"type":"function_call_output","name":"task","tool_call_id":"unknown","output":"x"},` + task,
		"unknown alias":                  alias + "," + task,
		"reference after result":         alias + "," + call,
		"multiple anchors":               call + "," + call + "," + alias,
		"multiple results":               call + "," + alias + "," + alias,
		"existing result":                call + "," + alias + `,{"type":"function_call_output","call_id":"call_1","output":"existing"}`,
		"conflicting fields":             call + `,{"type":"function_call_output","call_id":"call_1","tool_call_id":"call_2","output":"x"}`,
		"conflicting name":               call + `,{"type":"function_call_output","name":"other","tool_call_id":"call_1","output":"x"}`,
		"wrong type":                     `{"type":"custom_tool_call","call_id":"call_1"},` + alias,
		"blank ID":                       `{"type":"function_call_output","name":"task","call_id":" ","output":"x"}`,
		"blank alias without task":       `{"type":"function_call_output","name":"task","tool_call_id":"","output":"x"}`,
		"null ID is not a placeholder":   task + `,{"type":"function_call_output","call_id":null,"output":"x"}`,
		"invalid ID with task":           task + `,{"type":"function_call_output","tool_call_id":123,"output":"x"}`,
		"blank ID with ambiguous alias":  call + "," + call + `,{"type":"function_call_output","call_id":"","tool_call_id":"call_1","output":"x"}`,
		"incomplete result":              `{"type":"function_call_output","name":"task","status":"in_progress","output":"x"}`,
		"pending call":                   `{"type":"function_call","call_id":"call_1","status":"in_progress"},` + alias,
		"nested opaque content":          `{"type":"function_call_output","name":"task","output":"x","other":[{"encrypted_content":"opaque"}]}`,
		"non-text output":                `{"type":"function_call_output","name":"task","output":[{"type":"input_image","image_url":"opaque"}]}`,
		"duplicate key":                  `{"type":"function_call_output","name":"x","output":"x","out\u0070ut":"y"}`,
		"partial rewrite":                named + "," + alias,
	} {
		t.Run(name, func(t *testing.T) {
			body := wrap(input)
			got, reason := NormalizeOpenAIClientToolInputs(body, body)
			require.NotEmpty(t, reason)
			require.Equal(t, wrap(input), got)
		})
	}
}
