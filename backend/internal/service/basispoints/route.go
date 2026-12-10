package basispoints

import (
	"bytes"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/jsonfast"
	"github.com/tidwall/gjson"
)

// NativeFallbackReason reports declarations requiring the native Codex channel
// under the default fallback policy. This describes the bridge's capabilities,
// not whether the BPS upstream could support them through another protocol.
func NativeFallbackReason(body []byte) string {
	return NativeFallbackReasonWithSearch(body, false)
}

// NativeFallbackReasonWithSearch leaves image routing unchanged.
func NativeFallbackReasonWithSearch(body []byte, searchEnabled bool) string {
	if len(body) == 0 {
		return ""
	}
	// Invalid JSON also returns "", so absent any fallback tool token (and ASCII
	// \u escapes) no fallback reason can exist regardless of validity.
	if !bytes.Contains(body, []byte("image_generation")) &&
		(searchEnabled || !bytes.Contains(body, []byte("web_search"))) &&
		!jsonfast.HasASCIIIdentUnicodeEscape(body) {
		return ""
	}
	var choiceRaw, toolsRaw []byte
	var hasChoice, hasTools bool
	stopped, valid := jsonfast.ScanValidObjectFields(body, func(key, quoted []byte, needsDecode bool, s, e int) bool {
		switch {
		case !hasChoice && jsonfast.KeyEquals(key, quoted, needsDecode, "tool_choice"):
			choiceRaw, hasChoice = body[s:e], true
		case !hasTools && jsonfast.KeyEquals(key, quoted, needsDecode, "tools"):
			toolsRaw, hasTools = body[s:e], true
		}
		return true
	})
	if stopped || !valid {
		return ""
	}
	if hasChoice {
		choice := gjson.ParseBytes(choiceRaw)
		if choice.Type == gjson.String && choice.String() == "none" {
			return ""
		}
		switch choice.Get("type").String() {
		case "web_search", "web_search_preview", "web_search_preview_2025_03_11", "web_search_2025_08_26":
			if !searchEnabled {
				return "tool_choice"
			}
		case "image_generation":
			return "tool_choice"
		}
	}
	if hasTools {
		if tools := gjson.ParseBytes(toolsRaw); tools.IsArray() {
			fallback := ""
			tools.ForEach(func(_, tool gjson.Result) bool {
				kind := strings.ToLower(strings.TrimSpace(tool.Get("type").String()))
				switch kind {
				case "image_generation":
					fallback = "image_generation"
					return false
				case "web_search", "web_search_preview", "web_search_preview_2025_03_11", "web_search_2025_08_26":
					if !searchEnabled && (tool.Get("external_web_access").Bool() || tool.Get("search_context_size").String() == "high") {
						fallback = "web_search"
						return false
					}
				}
				return true
			})
			if fallback != "" {
				return fallback
			}
		}
	}
	// Inline data images are handled by Sub2API's local relay before Prepare;
	// leave them on BPS so the relay can rewrite them to signed HTTPS URLs.
	return ""
}
