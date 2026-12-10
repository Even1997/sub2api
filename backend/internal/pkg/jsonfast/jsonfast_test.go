//go:build unit

package jsonfast

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func refHasUniqueKeys(payload []byte, maxDepth int) bool {
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.UseNumber()
	var value func(int) bool
	value = func(depth int) bool {
		if depth > maxDepth {
			return false
		}
		token, err := decoder.Token()
		if err != nil {
			return false
		}
		delim, ok := token.(json.Delim)
		if !ok {
			return true
		}
		switch delim {
		case '{':
			keys := map[string]bool{}
			for decoder.More() {
				key, err := decoder.Token()
				if err != nil {
					return false
				}
				name, ok := key.(string)
				if !ok || keys[name] {
					return false
				}
				keys[name] = true
				if !value(depth + 1) {
					return false
				}
			}
			end, err := decoder.Token()
			return err == nil && end == json.Delim('}')
		case '[':
			for decoder.More() {
				if !value(depth + 1) {
					return false
				}
			}
			end, err := decoder.Token()
			return err == nil && end == json.Delim(']')
		default:
			return false
		}
	}
	if !value(0) {
		return false
	}
	_, err := decoder.Token()
	return err == io.EOF
}

func TestHasUniqueKeysMatchesReference(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"empty", ``},
		{"whitespace", `   `},
		{"empty_obj", `{}`},
		{"empty_arr", `[]`},
		{"simple_obj", `{"a":1,"b":"hello","c":true,"d":false,"e":null,"f":[1,-2.5,0,1e10,-3.14E-2]}`},
		{"dup_simple", `{"a":1,"a":2}`},
		{"dup_escaped", `{"a":1,"\u0061":2}`},
		{"dup_surrogate", `{"😀":1,"\uD83D\uDE00":2}`},
		{"many_keys_unique", `{"k1":1,"k2":2,"k3":3,"k4":4,"k5":5,"k6":6,"k7":7,"k8":8,"k9":9,"k10":10}`},
		{"many_keys_dup_late", `{"k1":1,"k2":2,"k3":3,"k4":4,"k5":5,"k6":6,"k7":7,"k8":8,"k9":9,"k1":10}`},
		{"many_keys_dup_escaped", `{"k1":1,"k2":2,"k3":3,"k4":4,"k5":5,"k6":6,"k7":7,"k8":8,"\u006b9":9,"k9":10}`},
		{"nested_dup", `{"a":{"b":[{"c":1,"c":2}]}}`},
		{"trailing_comma_obj", `{"a":1,}`},
		{"trailing_comma_arr", `[1,]`},
		{"trailing_data", `{} {}`},
		{"leading_zero", `{"a":01}`},
		{"neg_leading_zero", `{"a":-01}`},
		{"bad_fraction", `{"a":1.}`},
		{"bad_exponent", `{"a":1e}`},
		{"bad_escape", `{"a":"\x20"}`},
		{"short_unicode", `{"a":"\u123"}`},
		{"bad_unicode", `{"a":"\u123g"}`},
		{"control_char", "{\"a\":\"hi\nthere\"}"},
		{"valid_escapes", `{"a":"\"\\\/\b\f\n\r\t\u003c\u4e2d"}`},
		{"depth_128_ok", strings.Repeat(`[`, 128) + `1` + strings.Repeat(`]`, 128)},
		{"depth_129_fail", strings.Repeat(`[`, 129) + `1` + strings.Repeat(`]`, 129)},
		{"obj_depth_128_ok", strings.Repeat(`{"a":`, 128) + `1` + strings.Repeat(`}`, 128)},
		{"obj_depth_129_fail", strings.Repeat(`{"a":`, 129) + `1` + strings.Repeat(`}`, 129)},
		{"non_ascii_dup", `{"中文":1,"中文":2}`},
		{"non_ascii_unique", `{"中文":1,"英文":2}`},
		{"invalid_utf8_keys_same_replacement", "{\"a\xff\":1,\"a\xfe\":2}"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want := refHasUniqueKeys([]byte(tc.raw), 128)
			got := HasUniqueKeys([]byte(tc.raw), 128)
			require.Equal(t, want, got, "mismatch on %q", tc.raw)
		})
	}
}

func TestHasASCIIIdentUnicodeEscape(t *testing.T) {
	require.False(t, HasASCIIIdentUnicodeEscape([]byte(`{"text":"a \u003c b \u003e c \u0026 d \u4e2d\u6587 \u2014 \u000a"}`)))
	require.False(t, HasASCIIIdentUnicodeEscape([]byte(`{"text":"plain ascii without escapes"}`)))
	require.True(t, HasASCIIIdentUnicodeEscape([]byte(`{"type":"\u0061gent_message"}`)))
	require.True(t, HasASCIIIdentUnicodeEscape([]byte(`{"type":"\u0069nput_image"}`)))
	require.True(t, HasASCIIIdentUnicodeEscape([]byte(`{"\u0069d":"1"}`)))
	require.True(t, HasASCIIIdentUnicodeEscape([]byte(`{"type":"foo\u005fbar"}`)))
	require.True(t, HasASCIIIdentUnicodeEscape([]byte(`{"type":"A\u0030"}`)))
	require.True(t, HasASCIIIdentUnicodeEscape([]byte(`{"type":"\u0041"}`)))
	require.True(t, HasASCIIIdentUnicodeEscape([]byte(`{"bad":"\u12"}`)))
	require.True(t, HasASCIIIdentUnicodeEscape([]byte(`{"bad":"\uZZZZ"}`)))
}

func TestScanObjectAndArraySpans(t *testing.T) {
	raw := []byte(`{"model":"gpt-6.2","input":[{"role":"user","content":"hi"},{"type":"agent_message","encrypted_content":"abc"}],"stream":true}`)
	fields := map[string]string{}
	ok := ScanObjectFields(raw, func(key, quoted []byte, needsDecode bool, s, e int) bool {
		if KeyEquals(key, quoted, needsDecode, "model") {
			fields["model"] = string(raw[s:e])
		} else if KeyEquals(key, quoted, needsDecode, "input") {
			fields["input"] = string(raw[s:e])
		} else if KeyEquals(key, quoted, needsDecode, "stream") {
			fields["stream"] = string(raw[s:e])
		}
		return true
	})
	require.True(t, ok)
	require.Equal(t, `"gpt-6.2"`, fields["model"])
	require.Equal(t, `true`, fields["stream"])

	spans, ok := ScanArraySpans([]byte(fields["input"]))
	require.True(t, ok)
	require.Len(t, spans, 2)
	require.JSONEq(t, `{"role":"user","content":"hi"}`, fields["input"][spans[0].Start:spans[0].End])
	require.JSONEq(t, `{"type":"agent_message","encrypted_content":"abc"}`, fields["input"][spans[1].Start:spans[1].End])
}

func TestValidMatchesStdlib(t *testing.T) {
	cases := []string{
		``,
		`   `,
		`{}`,
		`[]`,
		`{"a":1,"a":2}`,
		`{"a":[true,false,null,-0.5e+2,"hello\u003c\u4e2d"]}`,
		`{"a":01}`,
		`{"a":1,}`,
		`[1,]`,
		`{} {}`,
		`{"a":"\u123"}`,
		`{"a":"bad` + "\n" + `str"}`,
		strings.Repeat(`[`, 10000) + `1` + strings.Repeat(`]`, 10000),
		strings.Repeat(`[`, 10001) + `1` + strings.Repeat(`]`, 10001),
	}
	for _, raw := range cases {
		want := json.Valid([]byte(raw))
		got := Valid([]byte(raw))
		require.Equal(t, want, got, "Valid mismatch for len=%d prefix=%q", len(raw), raw[:min(len(raw), 32)])
	}
}

func TestStreamObjectFieldsAndForEachArrayItem(t *testing.T) {
	raw := []byte(`{"model":"gpt-5.4","input":[{"id":1},{"id":2},{"id":3}],"tail":"ok"}`)
	var visited []string
	var items []string
	ok := StreamObjectFields(raw, func(key, quoted []byte, needsDecode bool, valStart int) (int, bool) {
		visited = append(visited, string(key))
		if KeyEquals(key, quoted, needsDecode, "input") {
			endPos, arrOK := ForEachArrayItemFrom(raw, valStart, func(start, end int) bool {
				items = append(items, string(raw[start:end]))
				return true
			})
			require.True(t, arrOK)
			return endPos, true
		}
		return 0, true
	})
	require.True(t, ok)
	require.Equal(t, []string{"model", "input", "tail"}, visited)
	require.Equal(t, []string{`{"id":1}`, `{"id":2}`, `{"id":3}`}, items)

	// Early stop in ForEachArrayItem + SkipValueAt resumes cleanly.
	var earlyItems []string
	var sawTail bool
	ok = StreamObjectFields(raw, func(key, quoted []byte, needsDecode bool, valStart int) (int, bool) {
		if KeyEquals(key, quoted, needsDecode, "input") {
			endPos, arrOK := ForEachArrayItemFrom(raw, valStart, func(start, end int) bool {
				earlyItems = append(earlyItems, string(raw[start:end]))
				return false
			})
			require.True(t, arrOK)
			require.Equal(t, 0, endPos)
			skippedEnd, skipped := SkipValueAt(raw, valStart)
			require.True(t, skipped)
			return skippedEnd, true
		}
		if KeyEquals(key, quoted, needsDecode, "tail") {
			sawTail = true
		}
		return 0, true
	})
	require.True(t, ok)
	require.Equal(t, []string{`{"id":1}`}, earlyItems)
	require.True(t, sawTail)

	// Malformed array fails closed.
	require.False(t, ForEachArrayItem([]byte(`[1, 2, ]`), func(_, _ int) bool { return true }))
	require.False(t, ForEachArrayItem([]byte(`{"not":"array"}`), func(_, _ int) bool { return true }))
}

func TestScanValidObjectFieldsAndStreamArrayItemsFrom(t *testing.T) {
	raw := []byte(`{"model":"gpt-5.4","input":[{"type":"message","id":"msg_1"},{"type":"function_call","call_id":"call_1","output":"ok"}]}`)
	var keys []string
	stopped, valid := ScanValidObjectFields(raw, func(key, quoted []byte, needsDecode bool, _, _ int) bool {
		keys = append(keys, string(key))
		return true
	})
	require.False(t, stopped)
	require.True(t, valid)
	require.Equal(t, []string{"model", "input"}, keys)

	// Trailing garbage invalidates ScanValidObjectFields.
	stopped, valid = ScanValidObjectFields([]byte(`{"a":1} {}`), func(_, _ []byte, _ bool, _, _ int) bool { return true })
	require.False(t, stopped)
	require.False(t, valid)

	// Early stop reports stopped=true, valid=false.
	stopped, valid = ScanValidObjectFields([]byte(`{"messages":[],"a":1}`), func(key, quoted []byte, needsDecode bool, _, _ int) bool {
		return !KeyEquals(key, quoted, needsDecode, "messages")
	})
	require.True(t, stopped)
	require.False(t, valid)

	// Single-pass StreamArrayItemsFrom + ScanObjectFieldsFrom visits each object once.
	var types []string
	ok := StreamObjectFields(raw, func(key, quoted []byte, needsDecode bool, valStart int) (int, bool) {
		if !KeyEquals(key, quoted, needsDecode, "input") {
			return 0, true
		}
		endPos, arrOK := StreamArrayItemsFrom(raw, valStart, func(itemStart int) (int, bool) {
			var typ string
			itemEnd, objOK := ScanObjectFieldsFrom(raw, itemStart, func(k, q []byte, nd bool, s, e int) bool {
				if KeyEquals(k, q, nd, "type") {
					v, vok := StringValueView(raw[s:e])
					require.True(t, vok)
					typ = v
				}
				return true
			})
			require.True(t, objOK)
			types = append(types, typ)
			return itemEnd, true
		})
		require.True(t, arrOK)
		return endPos, true
	})
	require.True(t, ok)
	require.Equal(t, []string{"message", "function_call"}, types)

	// StringValueView handles both unescaped and escaped JSON strings.
	v, vok := StringValueView([]byte(`"plain_value"`))
	require.True(t, vok)
	require.Equal(t, "plain_value", v)
	v, vok = StringValueView([]byte(`"hello\u0020world"`))
	require.True(t, vok)
	require.Equal(t, "hello world", v)
	_, vok = StringValueView([]byte(`123`))
	require.False(t, vok)
}

func TestSkipStringSWARExhaustive(t *testing.T) {
	// Test every single byte value 0..255 at every offset 0..15 inside a JSON string
	// surrounded by boundary bytes to prove zero false positives and zero false negatives.
	fills := []byte{'a', ' ', 0x7f, 0x80, 0xfe, 0xff}
	for _, fill := range fills {
		for offset := 0; offset < 16; offset++ {
			for b := 0; b < 256; b++ {
				var buf bytes.Buffer
				buf.WriteByte('"')
				for i := 0; i < offset; i++ {
					buf.WriteByte(fill)
				}
				buf.WriteByte(byte(b))
				for i := 0; i < 16; i++ {
					buf.WriteByte(fill)
				}
				buf.WriteByte('"')
				raw := buf.Bytes()

				s := scanner{data: raw, maxDepth: 16}
				gotOK := s.skipString()
				switch {
				case b < 0x20:
					require.False(t, gotOK, "control byte 0x%02x at offset %d fill 0x%02x must fail", b, offset, fill)
				case b == '"':
					require.True(t, gotOK, "quote at offset %d fill 0x%02x must terminate string", offset, fill)
					require.Equal(t, offset+2, s.pos)
				case b == '\\':
					// Next byte is fill; only valid if fill is a valid escape char (none of fills is).
					require.False(t, gotOK, "backslash followed by 0x%02x at offset %d must fail", fill, offset)
				default:
					require.True(t, gotOK, "normal byte 0x%02x at offset %d fill 0x%02x must succeed", b, offset, fill)
					require.Equal(t, len(raw), s.pos)
				}
			}
		}
	}
	// Valid escapes at all alignments 0..15.
	escapes := []string{`\"`, `\\`, `\/`, `\b`, `\f`, `\n`, `\r`, `\t`, `\u003c`, `\u4e2d`}
	for offset := 0; offset < 16; offset++ {
		for _, esc := range escapes {
			raw := []byte(`"` + strings.Repeat("x", offset) + esc + strings.Repeat("y", 17) + `"`)
			s := scanner{data: raw, maxDepth: 16}
			require.True(t, s.skipString(), "offset=%d esc=%s", offset, esc)
			require.Equal(t, len(raw), s.pos)
		}
	}
}

func TestCanonicalSHA256(t *testing.T) {
	eqPairs := [][2]string{
		{`{"a":1,"b":2}`, ` { "b" : 2 , "a" : 1 } `},
		{`{"a":"<hello>&"}`, `{"a":"\u003chello\u003e\u0026"}`},
		{`{"\u0061":"\/"}`, `{"a":"/"}`},
		{`{"a":1,"a":2}`, `{"a":2}`},
		{`{"nested":[{"x":1,"y":[true,false,null,"ok"]}]}`, `{"nested":[ { "y": [true, false, null, "\u006fk"], "x": 1 } ]}`},
		{`{"k1":1,"k2":2,"k3":3,"k4":4,"k5":5,"k6":6,"k7":7,"k8":8,"k9":9,"k10":10}`, `{"k10":10,"k9":9,"k8":8,"k7":7,"k6":6,"k5":5,"k4":4,"k3":3,"k2":2,"k1":1}`},
		{`{"emoji":"😀"}`, `{"emoji":"\uD83D\uDE00"}`},
		{`{}`, `{   }`},
		{`[]`, `[   ]`},
	}
	for _, pair := range eqPairs {
		h1, ok1 := CanonicalSHA256([]byte(pair[0]))
		h2, ok2 := CanonicalSHA256([]byte(pair[1]))
		require.True(t, ok1, "first=%s", pair[0])
		require.True(t, ok2, "second=%s", pair[1])
		require.Equal(t, h1, h2, "must match: %s vs %s", pair[0], pair[1])
	}

	neqPairs := [][2]string{
		{`[1,2]`, `[2,1]`},
		{`{"a":1}`, `{"a":1.0}`},
		{`{"a":"1"}`, `{"a":1}`},
		{`{"a":true}`, `{"a":"true"}`},
		{`{"a":null}`, `{"a":false}`},
		{`{"a":1}`, `{"b":1}`},
		{`{"a":[]}`, `{"a":{}}`},
	}
	for _, pair := range neqPairs {
		h1, ok1 := CanonicalSHA256([]byte(pair[0]))
		h2, ok2 := CanonicalSHA256([]byte(pair[1]))
		require.True(t, ok1)
		require.True(t, ok2)
		require.NotEqual(t, h1, h2, "must differ: %s vs %s", pair[0], pair[1])
	}

	invalid := []string{``, `   `, `{"a":}`, `[1,]`, `{} {}`, `{"a":1} trailing`}
	for _, raw := range invalid {
		_, ok := CanonicalSHA256([]byte(raw))
		require.False(t, ok, "must fail: %q", raw)
	}
}

func BenchmarkSkipLargeString(b *testing.B) {
	payload := []byte(`{"model":"gpt-5.4","input":[{"type":"message","role":"user","content":"` + strings.Repeat("abcdefghij0123456789", 50000) + `"}]}`)
	b.SetBytes(int64(len(payload)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if !Valid(payload) {
			b.Fatal("expected valid")
		}
	}
}

func BenchmarkCanonicalSHA256_1MB(b *testing.B) {
	payload := []byte(`[{"type":"message","role":"user","content":"` + strings.Repeat("abcdefghij0123456789", 50000) + `"}]`)
	b.SetBytes(int64(len(payload)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, ok := CanonicalSHA256(payload); !ok {
			b.Fatal("expected valid")
		}
	}
}
