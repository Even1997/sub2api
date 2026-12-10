//go:build unit

package handler

import (
	"encoding/json"
	"strings"
	"testing"
)

func buildBenchHandlerLargeResponsesBody() []byte {
	blob := strings.Repeat(`line with \u003ctag\u003e & max value and normal text `, 200)
	input := make([]any, 0, 80)
	for i := 0; i < 40; i++ {
		input = append(input,
			map[string]any{
				"type": "message",
				"role": "user",
				"content": []any{
					map[string]any{"type": "input_text", "text": blob},
				},
			},
			map[string]any{
				"type":    "function_call_output",
				"call_id": "call_123",
				"output":  blob,
			},
		)
	}
	payload := map[string]any{
		"model":        "gpt-5.4",
		"stream":       true,
		"instructions": strings.Repeat("system instructions ", 400),
		"tools": []any{
			map[string]any{
				"type":        "function",
				"name":        "exec_command",
				"description": "run command in workspace",
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"cmd": map[string]any{"type": "string"},
					},
				},
			},
			map[string]any{
				"type":        "namespace",
				"name":        "codex_app",
				"description": "desktop namespace",
				"tools": []any{
					map[string]any{"type": "function", "name": "create_thread"},
					map[string]any{"type": "function", "name": "automation_update"},
				},
			},
		},
		"input": input,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		panic(err)
	}
	return raw
}

func BenchmarkOpenAIHandlerHotPath_LargeBody(b *testing.B) {
	body := buildBenchHandlerLargeResponsesBody()
	b.Logf("handler benchmark payload size = %d bytes", len(body))

	b.Run("normalizeCodexPageContext", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_, _ = normalizeCodexPageContext(body)
		}
	})
	b.Run("normalizeCodexAutomationBootstrap", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_, _ = normalizeCodexAutomationBootstrap(body)
		}
	})
	b.Run("normalizeCodexDelegationBootstrap", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_, _ = normalizeCodexDelegationBootstrap(body)
		}
	})
	b.Run("requestMaxOutputTokens", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = requestMaxOutputTokens(body)
		}
	})
	b.Run("hasUniqueJSONMembers", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = hasUniqueJSONMembers(body)
		}
	})
}
