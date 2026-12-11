//go:build unit

package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

func TestRequestViewBridgeMatchesBody(t *testing.T) {
	for _, body := range []string{
		`{}`, `{"input":"<sub2api-claude-code-todo-guard>"}`,
		`{"input":"ordinary","prompt_cache_key":" anthropic-cache-session "}`,
		`{"prompt_cache_ke\u0079":"anthropic-digest-1"}`,
		`{"input":{"prompt_cache_key":"anthropic-cache-nested"}}`,
		`{"prompt_cache_key":null,"prompt_cache_key":"anthropic-metadata-second"}`,
		`{"prompt_cache_key":"anthropic-cache-first","input":[`,
	} {
		raw := []byte(body)
		view := newOpenAIRequestView(raw)
		if got, want := view.isCompatMessagesBridge(), isOpenAICompatMessagesBridgeBody(raw); got != want {
			t.Errorf("bridge(%s) = %v, want %v", body, got, want)
		}
	}
}

func TestImageNormalizationUsesCurrentTools(t *testing.T) {
	for _, tc := range []struct {
		body string
		want bool
	}{
		{`{"model":"gpt-image-2","input":[{"tools":[{"type":"image_generation","format":"png"}]}]}`, false},
		{`{"tools":[{"type":"image_generation"}]}`, false},
		{`{"tools":[{"type":"function","description":"image_generation"}]}`, false},
		{`{"tools":[],"tools":[{"type":"image_generation","format":"png"}]}`, false},
		{`{"tools":[{"type":"image_generation","format":"png"}],"tools":[]}`, true},
		{`{"t\u006fols":[{"type":"image_generatio\u006e","compression":50}]}`, true},
		{`{"tools":[{"type":"image_generation","model":"GPT-IMAGE-2","input_fidelity":"high"}]}`, true},
		{`{"tools":[{"type":"image_generation","format":"png"}],"input":[`, false},
	} {
		body := []byte(tc.body)
		view := newOpenAIRequestView(body)
		if got := openAIImageToolsNeedNormalization(view.body, view.Tools); got != tc.want {
			t.Errorf("view normalization(%s) = %v, want %v", body, got, tc.want)
		}
		if got := openAIRequestBodyImageGenerationToolNeedsNormalization(body); got != tc.want {
			t.Errorf("body normalization(%s) = %v, want %v", body, got, tc.want)
		}
	}
}

// Reference from v2.27.2: independently look up each field and preserve JSON numbers.
func referenceControlsDigest(raw []byte) [32]byte {
	fields := []string{"tools", "tool_choice", "parallel_tool_calls", "instructions", "functions", "function_call"}
	selected := make(map[string]any)
	for _, field := range fields {
		value := gjson.GetBytes(raw, field)
		if !value.Exists() {
			if field != "functions" && field != "function_call" {
				selected[field] = nil
			}
			continue
		}
		dec := json.NewDecoder(strings.NewReader(value.Raw))
		dec.UseNumber()
		var decoded any
		if dec.Decode(&decoded) != nil {
			return [32]byte{}
		}
		selected[field] = []any{true, decoded}
	}
	canonical, err := json.Marshal(selected)
	if err != nil {
		return [32]byte{}
	}
	return sha256.Sum256(canonical)
}

func TestRecoveryControlsDigestMatchesReference(t *testing.T) {
	for _, body := range []string{
		`{}`, `{"functions":null,"tools":null}`,
		`{"tools":[],"function_call":false,"tool_choice":"auto","instructions":"","functions":[],"parallel_tool_calls":true}`,
		`{"input":{"tools":[1]},"to\u006fls":[{"n":9007199254740993,"sub":[1e3,1.00]}],"tools":[2]}`,
		`{"instructions":"甲\n乙","instructions":null,"model":"gpt-5"}`,
		`{"instructions":"partial","input":[`, `{"tools":[}`, `null`,
	} {
		raw := []byte(body)
		if got, want := openAI409ControlsDigest(raw), referenceControlsDigest(raw); got != want {
			t.Errorf("digest(%s): got %x, want %x", body, got, want)
		}
	}
}

func BenchmarkLargeResponsesScans(b *testing.B) {
	for _, mib := range []int{2, 16, 97} {
		b.Run(fmt.Sprintf("%dMiB", mib), func(b *testing.B) {
			input := bytes.Repeat([]byte("x"), mib<<20)
			for _, tc := range []struct{ name, before, after string }{
				{"missing", "", ""},
				{"keyFirst", `"prompt_cache_key":"anthropic-cache-test",`, ""},
				{"ordinaryKeyLast", "", `,"prompt_cache_key":"ordinary"`},
			} {
				body := append([]byte(`{`+tc.before+`"input":[{"content":"`), input...)
				body = append(body, `"}]`+tc.after+`,"instructions":"test","tools":[]}`...)
				b.Run(tc.name, func(b *testing.B) {
					for _, reuse := range []bool{false, true} {
						name := "lookup"
						if reuse {
							name = "reuse"
						}
						b.Run(name, func(b *testing.B) {
							b.ReportAllocs()
							for b.Loop() {
								v := newOpenAIRequestView(body)
								if reuse {
									_ = v.isCompatMessagesBridge()
								} else {
									_ = isOpenAICompatMessagesBridgeBody(v.body)
								}
							}
						})
					}
					if tc.name != "missing" {
						return
					}
					for _, bc := range []struct {
						name string
						fn   func([]byte) [32]byte
					}{
						{"oldDigest", referenceControlsDigest}, {"digest", openAI409ControlsDigest},
					} {
						b.Run(bc.name, func(b *testing.B) {
							b.ReportAllocs()
							for b.Loop() {
								_ = bc.fn(body)
							}
						})
					}
				})
			}
		})
	}
}

func BenchmarkRecoveryControlsToolHistory(b *testing.B) {
	body := buildRealistic2MBResponsesPayload(b)
	if openAI409ControlsDigest(body) != referenceControlsDigest(body) {
		b.Fatal("digest changed for tool history")
	}
	for _, bc := range []struct {
		name string
		fn   func([]byte) [32]byte
	}{{"old", referenceControlsDigest}, {"new", openAI409ControlsDigest}} {
		b.Run(bc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = bc.fn(body)
			}
		})
	}
}

// Exercise the HTTP API-key Forward path without network latency or a
// second copy of the outbound body in the simulated upstream.
func BenchmarkForward16MiBHistory(b *testing.B) {
	body := []byte(`{"model":"gpt-5","stream":false,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"` +
		strings.Repeat("x", 16<<20) + `"}]}]}`)
	benchmarkForwardHistory(b, body, nil)
}

func BenchmarkForward16MiB409Replay(b *testing.B) {
	entry := `{"type":"message","role":"user","content":[{"type":"input_text","text":"` +
		strings.Repeat(`Synthetic tool output: line 01\nvalue = 12345.  `, (16<<20)/32/50) + `"}]}`
	prefix := `{"model":"gpt-5","stream":false,"input":[` + strings.Repeat(entry+",", 31) + entry +
		`],"tools":[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{"q":{"type":"string"}}}}],"instructions":"inspect history", "padding":"`
	body := []byte(prefix + strings.Repeat(" ", (16<<20)-len(prefix)-2) + `"}`)
	snapshot := &openAIAgentRecoveryRequest{omittedHistory: true, keyID: 1, userID: 1, session: "fixture", model: "gpt-5",
		inputDigest: openAIAgentRecoveryInputDigest(body), replayControlsDigest: openAI409ControlsDigest(body)}
	benchmarkForwardHistory(b, body, snapshot)
}

func benchmarkForwardHistory(b *testing.B, body []byte, replay *openAIAgentRecoveryRequest) {
	gin.SetMode(gin.TestMode)
	upstream := &httpUpstreamStub{}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
		Credentials: map[string]any{"api_key": "test", "base_url": "https://example.com"},
		Extra:       map[string]any{"use_responses_api": true}}
	b.ReportAllocs()
	for b.Loop() {
		upstream.resp = &http.Response{StatusCode: 200,
			Header: http.Header{"Content-Type": {"application/json"}},
			Body:   io.NopCloser(strings.NewReader(`{"usage":{"input_tokens":1,"output_tokens":2}}`))}
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		if replay != nil {
			snapshot := *replay
			c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), openAIAgentRecoveryContextKey{}, &snapshot))
		}
		SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
		if result, err := svc.Forward(c.Request.Context(), c, account, body); err != nil || result == nil || result.Usage.OutputTokens != 2 {
			b.Fatalf("forward did not complete: %v", err)
		}
	}
}
