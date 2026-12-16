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
	replay := strings.Replace(raw, `],"metadata"`, ", "+old+`],"metadata"`, 1)
	deduped, err := normalizeOpenAICustomToolResults([]byte(replay))
	require.NoError(t, err)
	require.Equal(t, got, deduped)
	duplicateKey := strings.Replace(old, `"call_id"`, `"output":"other","call_id"`, 1)
	_, err = normalizeOpenAICustomToolResults([]byte(`{"input":[` + call + "," + duplicateKey + "," + duplicateKey + `]}`))
	require.ErrorContains(t, err, "ambiguous")
	withNull := `{"conversation":null,"input":[` + pair + `]}`
	got, err = normalizeOpenAICustomToolResults([]byte(withNull))
	require.NoError(t, err)
	require.Equal(t, strings.Replace(withNull, "function_call_output", "custom_tool_call_output", 1), string(got))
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
	failed := strings.Replace(result, "saved", "failed", 1)
	reordered := `{"output":"saved","type":"custom_tool_call_output","call_id":"ctc_private"}`
	alias := strings.Replace(call, "ctc_private", "call_private", 1)
	long := strings.Repeat("x", 70)
	for _, tc := range []struct {
		name, input string
		valid       bool
	}{
		{"complete", call + "," + result, true},
		{"identical_replay", call + "," + result + ", " + result + "," + result, true},
		{"legacy_replay", call + "," + legacy + "," + legacy, true},
		{"different_output", call + "," + result + "," + failed, true},
		{"different_metadata", call + "," + result + "," + strings.Replace(result, "}", `,"id":"new"}`, 1), true},
		{"different_order", call + "," + result + "," + reordered, true},
		{"interleaved_replays", call + "," + result + "," + failed + "," + failed + "," + result, true},
		{"mixed", call + "," + result + "," + legacy, true},
		{"mixed_legacy_first", call + "," + legacy + "," + result, true},
		{"missing_output_field", call + `,{"type":"custom_tool_call_output","call_id":"ctc_private"}`, false},
		{"mistyped_result", call + "," + legacy, true},
		{"codex_alias", alias + "," + strings.Replace(result, "ctc_private", "fc_private", 1), true},
		{"long_alias", strings.Replace(alias, "private", long, 1) + "," + strings.Replace(result, "ctc_private", "fc_"+long, 1), true},
		{"item_id_fallback", strings.Replace(call, `"call_id"`, `"id"`, 1) + "," + result, true},
		{"duplicate_after_rewrite", alias + "," + strings.Replace(legacy, "ctc_private", "call_private", 1) + "," + result, false},
		{"duplicate_after_rewrite_with_space", strings.ReplaceAll(alias+","+strings.Replace(legacy, "ctc_private", "call_private", 1)+","+result, "private", "private "), false},
		{"colliding_pairs", alias + "," + strings.Replace(result, "ctc_private", "call_private", 1) + "," + call + "," + result, false},
		{"independent_function", call + `,{"type":"function_call","call_id":"call_private","name":"other","arguments":"{}"},{"type":"function_call_output","call_id":"call_private","output":"other"},` + result, true},
		{"missing", call, false},
		{"out_of_order", result + "," + call, false},
		{"duplicate_call", call + "," + call + "," + legacy, false},
		{"missing_id", `{"type":"custom_tool_call","input":"edit"}`, false},
		{"null", call + `,{"type":"custom_tool_call_output","call_id":"ctc_private","output":null}`, false},
		{"other_call", call + `,{"type":"custom_tool_call_output","call_id":"different","output":"saved"}`, false},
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
				switch tc.name {
				case "out_of_order":
					require.Contains(t, rec.Body.String(), "must follow")
				case "null", "missing_output_field":
					require.Contains(t, rec.Body.String(), "non-null output")
				}
				return
			}
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Len(t, bodies, 1)
			items := gjson.GetBytes(bodies[0], "input").Array()
			if tc.name == "independent_function" {
				require.Len(t, items, 4)
				require.Equal(t, "function_call_output", items[2].Get("type").String())
				require.Equal(t, "fc_private", items[2].Get("call_id").String())
				require.Equal(t, "custom_tool_call_output", items[3].Get("type").String())
				return
			}
			switch tc.name {
			case "different_output", "different_metadata", "different_order", "interleaved_replays":
				require.Len(t, items, 3)
				require.Equal(t, "custom_tool_call_output", items[2].Get("type").String())
				require.Equal(t, items[0].Get("call_id").String(), items[2].Get("call_id").String())
				want := "saved"
				if tc.name == "different_output" || tc.name == "interleaved_replays" {
					want = "failed"
				}
				require.Equal(t, want, items[2].Get("output").String())
			default:
				require.Len(t, items, 2)
			}
			require.NotEmpty(t, items[0].Get("call_id").String())
			require.Equal(t, "custom_tool_call_output", items[1].Get("type").String())
			require.Equal(t, items[0].Get("call_id").String(), items[1].Get("call_id").String())
			require.Equal(t, "saved", items[1].Get("output").String())
		})
	}
}
