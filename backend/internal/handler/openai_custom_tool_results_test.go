//go:build unit

package handler

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestCustomToolResultBoundaries(t *testing.T) {
	const call = `{"type":"custom_tool_call","call_id":"c1","input":"a"}`
	const old = `{"type":"function_call_output","call_id":"c1","output":[{"type":"input_text","text":"done"}]}`
	pair := call + "," + old
	raw := "  " + `{"input":[` + pair + "," + strings.ReplaceAll(pair, "c1", "c2") + `],"metadata":{"n":9007199254740993}}`
	got, err := normalizeOpenAICustomToolResults([]byte(raw))
	require.NoError(t, err)
	require.Equal(t, strings.ReplaceAll(raw, "function_call_output", "custom_tool_call_output"), string(got))
	for _, untouched := range []string{
		`{"input":[{"type":"function_call","call_id":"c1"},` + old + `]}`,
		`{"input":[` + call + `,{"type":"item_reference","id":"fc_previous"}]}`,
		`{"conversation":"conv_previous","input":[` + call + `]}`,
		`{"input":[{"type":"custom_tool_call_output","call_id":"c1","output":"delta"}]}`,
	} {
		got, err = normalizeOpenAICustomToolResults([]byte(untouched))
		require.NoError(t, err)
		require.Equal(t, untouched, string(got))
	}
}

func TestResponsesCustomToolResults(t *testing.T) {
	const call = `{"type":"custom_tool_call","name":"editor","call_id":"ctc_private","input":"edit"}`
	const result = `{"type":"custom_tool_call_output","call_id":"ctc_private","output":"saved"}`
	const legacy = `{"type":"function_call_output","call_id":"ctc_private","output":"saved"}`
	for _, tc := range []struct {
		name, input string
		valid       bool
	}{
		{"complete", call + "," + result, true},
		{"mistyped_result", call + "," + legacy, true},
		{"missing", call, false},
		{"out_of_order", result + "," + call, false},
		{"duplicate_call", call + "," + call + "," + legacy, false},
		{"missing_id", `{"type":"custom_tool_call","input":"edit"}`, false},
		{"null", call + `,{"type":"custom_tool_call_output","call_id":"ctc_private","output":null}`, false},
		{"other_call", call + `,{"type":"custom_tool_call_output","call_id":"different","output":"saved"}`, false},
		{"ambiguous", call + "," + result + "," + legacy, false},
		{"conflicting_call", call + `,{"type":"function_call","call_id":"ctc_private","name":"other","arguments":"{}"},` + legacy, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := newAstraProCapturedUpstream(astra200())
			h := newOpenAIResponsesFailoverTestHandler(t, upstream)
			c, rec := newAstraProFailoverContext(t, `{"model":"gpt-6-astra","input":[`+tc.input+`]}`)
			h.Responses(c)
			_, _, bodies := upstream.snapshot()
			if !tc.valid {
				require.Empty(t, bodies)
				require.Equal(t, http.StatusBadRequest, rec.Code)
				require.Contains(t, rec.Body.String(), "custom_tool_call")
				require.NotContains(t, rec.Body.String(), "ctc_private")
				return
			}
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Len(t, bodies, 1)
			items := gjson.GetBytes(bodies[0], "input").Array()
			require.Len(t, items, 2)
			require.Equal(t, "custom_tool_call_output", items[1].Get("type").String())
			require.Equal(t, items[0].Get("call_id").String(), items[1].Get("call_id").String())
			require.Equal(t, "saved", items[1].Get("output").String())
		})
	}
}
