//go:build unit

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func buildRealistic2MBResponsesPayload(b *testing.B) []byte {
	b.Helper()
	// Mimics server40 /v1/responses traffic: ~2 MB JSON body with ~120 history items
	// (user/assistant messages, tool calls + large tool outputs containing code with \u003c / parentheses),
	// tools definitions, instructions, model, stream=true, prompt_cache_key.
	codeChunk := strings.Repeat("func process(a, b int) bool { return a < b && b > 0 } // \u4e2d\u6587\n", 260) // ~17 KB
	items := make([]map[string]any, 0, 120)
	for i := 0; i < 38; i++ {
		items = append(items,
			map[string]any{
				"type": "message",
				"id":   fmt.Sprintf("msg_%04d", i),
				"role": "user",
				"content": []map[string]any{
					{"type": "input_text", "text": fmt.Sprintf("Turn %d: please inspect and optimize module %d", i, i)},
				},
			},
			map[string]any{
				"type":      "function_call",
				"id":        fmt.Sprintf("fc_%04d", i),
				"call_id":   fmt.Sprintf("call_%04d", i),
				"name":      "read_file",
				"arguments": fmt.Sprintf(`{"path":"backend/internal/service/file_%d.go"}`, i),
				"status":    "completed",
			},
			map[string]any{
				"type":    "function_call_output",
				"id":      fmt.Sprintf("fc_out_%04d", i),
				"call_id": fmt.Sprintf("call_%04d", i),
				"output":  codeChunk,
				"status":  "completed",
			},
		)
	}
	items = append(items, map[string]any{
		"type": "message",
		"role": "user",
		"content": []map[string]any{
			{"type": "input_text", "text": "Now summarize the CPU bottleneck and propose code fixes."},
		},
	})

	tools := make([]map[string]any, 0, 12)
	for i := 0; i < 12; i++ {
		tools = append(tools, map[string]any{
			"type":        "function",
			"name":        fmt.Sprintf("tool_%d", i),
			"description": "Execute workspace helper action",
			"parameters": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":  map[string]any{"type": "string", "pattern": "^[a-zA-Z0-9_./-]+$"},
					"limit": map[string]any{"type": "integer"},
				},
				"required":             []string{"path"},
				"additionalProperties": false,
			},
		})
	}

	payload := map[string]any{
		"model":            "gpt-6.2-sol",
		"stream":           true,
		"instructions":     strings.Repeat("You are an expert software engineer. ", 80),
		"input":            items,
		"tools":            tools,
		"prompt_cache_key": "sess_0123456789abcdef",
		"service_tier":     "default",
		"reasoning":        map[string]any{"effort": "high"},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		b.Fatal(err)
	}
	return raw
}

func BenchmarkOpenAIHotPath_2MB(b *testing.B) {
	body := buildRealistic2MBResponsesPayload(b)
	b.Logf("payload size: %.2f MB (%d bytes)", float64(len(body))/(1024*1024), len(body))

	b.Run("openAIReadableShadowCandidate", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(body)))
		for i := 0; i < b.N; i++ {
			_ = openAIReadableShadowCandidate(body)
		}
	})
	b.Run("openAI409HasReadableIntent", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(body)))
		for i := 0; i < b.N; i++ {
			_ = openAI409HasReadableIntent(body)
		}
	})
	b.Run("openAIEncryptedJSONUnambiguous", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(body)))
		for i := 0; i < b.N; i++ {
			_ = openAIEncryptedJSONUnambiguous(body)
		}
	})
	b.Run("openAIRequestBodyMayContainEmptyBase64InputImage", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(body)))
		for i := 0; i < b.N; i++ {
			_ = openAIRequestBodyMayContainEmptyBase64InputImage(body)
		}
	})
	b.Run("sanitizeOpenAIResponsesToolSchemasForPlatform", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(body)))
		for i := 0; i < b.N; i++ {
			_, _, _ = sanitizeOpenAIResponsesToolSchemasForPlatform(body, PlatformOpenAI)
		}
	})
	b.Run("sanitizeOpenAIResponsesInputItemIDs", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(body)))
		for i := 0; i < b.N; i++ {
			_, _, _ = sanitizeOpenAIResponsesInputItemIDs(body)
		}
	})
	b.Run("inspectOpenAIWSCompletedTools", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(body)))
		for i := 0; i < b.N; i++ {
			_, _ = inspectOpenAIWSCompletedTools(body)
		}
	})
	b.Run("openAIAgentRecoveryItemDigests", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(body)))
		for i := 0; i < b.N; i++ {
			_ = openAIAgentRecoveryItemDigests(body)
		}
	})
	b.Run("newOpenAIRequestView", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(body)))
		for i := 0; i < b.N; i++ {
			_ = newOpenAIRequestView(body)
		}
	})
	b.Run("normalizeResponsesLegacyIngress", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(body)))
		for i := 0; i < b.N; i++ {
			_, _, _ = normalizeResponsesLegacyIngress(body, func() int { return 0 })
		}
	})
	b.Run("stripOpenAICodexUnsupportedWebSearchFields", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(body)))
		for i := 0; i < b.N; i++ {
			_, _, _ = stripOpenAICodexUnsupportedWebSearchFields(body)
		}
	})
	b.Run("ValidateOpenAIServiceTierField", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(body)))
		for i := 0; i < b.N; i++ {
			_, _ = ValidateOpenAIServiceTierField(body)
		}
	})
	b.Run("CanonicalRequestedReasoningEffort", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(body)))
		for i := 0; i < b.N; i++ {
			_ = CanonicalRequestedReasoningEffort(body, "gpt-6.2-sol")
		}
	})
	b.Run("observeOpenAIAgentRecoveryOutput_SSEDelta", func(b *testing.B) {
		gin.SetMode(gin.TestMode)
		delta := []byte(`{"type":"response.output_text.delta","sequence_number":42,"item_id":"msg_1","output_index":0,"content_index":0,"delta":"hello world"}`)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		req := &openAIAgentRecoveryRequest{userID: 1, keyID: 1, groupID: 1}
		req.delivery = &openAIAgentRecoveryDelivery{request: req, toolEnabled: true, ctx: context.Background()}
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(
			context.WithValue(context.Background(), openAIAgentRecoveryContextKey{}, req),
		)
		b.ReportAllocs()
		b.SetBytes(int64(len(delta)))
		for i := 0; i < b.N; i++ {
			_ = observeOpenAIAgentRecoveryOutput(c, delta, true)
		}
	})
}
