package service

import (
	"context"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/pkg/requesttiming"
)

// Measure from this turn's clock. Control frames and terminal-only failures
// cannot start a first-response sample.
func (s *OpenAIGatewayService) observeWSFirstToken(ctx context.Context, first **int, firstResponse bool, start time.Time, message []byte, kind string) {
	if *first != nil {
		return
	}
	if firstResponse {
		if timingTerminal(kind) != "" || !openai.WSResponseEvent(message, kind) {
			return
		}
	} else if !openAIWSFirstTokenEventFunc(s.openAITTFTMode(ctx))(kind, message) {
		return
	}
	ms := max(0, int(requesttiming.Now(ctx).Sub(start).Milliseconds()))
	*first = &ms
}

// openAIWSFirstTokenEventFunc applies the configured TTFT mode to WebSocket
// events so they report first-token time on the same basis as SSE streams.
// codex.* frames are WebSocket-only out-of-band events, not model output.
func openAIWSFirstTokenEventFunc(mode string) func(eventType string, message []byte) bool {
	return func(eventType string, message []byte) bool {
		if strings.HasPrefix(strings.TrimSpace(eventType), "codex.") {
			return false
		}
		return openAIStreamDataStartsTTFT(string(message), eventType, false, mode)
	}
}
