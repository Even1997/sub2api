package requesttiming

import (
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/util/transportdiag"
)

// WSTurnEvents belongs to one response, never to a pooled socket. Only the
// upstream reader updates it. Do not retain payloads or the connection context.
type WSTurnEvents struct {
	first map[string]float64
}

func (w *WSTurnEvents) Observe(elapsed time.Duration, data []byte, kind string) {
	if elapsed < 0 {
		return
	}
	ms := float64(elapsed) / float64(time.Millisecond)
	if w.first == nil {
		if !openai.WSResponseEvent(data, kind) {
			return
		}
		w.first = map[string]float64{"first_upstream_event": ms}
	}
	if _, seen := w.first["first_semantic"]; !seen && openai.ResponseStartsSemanticOutput(data, kind) {
		w.first["first_semantic"] = ms
	}
	_, hasReason := w.first["first_reasoning"]
	_, hasText := w.first["first_visible_text"]
	if !needsTypedContent(kind, hasReason, hasText) {
		return
	}
	reason, text := typedContent(data, kind)
	if reason && !hasReason {
		w.first["first_reasoning"] = ms
	}
	if text && !hasText {
		w.first["first_visible_text"] = ms
	}
}

// Finish materializes a completed turn for the existing asynchronous usage
// writer. WS event receipt provides no evidence of HTTP headers or SSE flush.
func (w WSTurnEvents) Finish(start time.Time, duration time.Duration, account, proxy int64, mode, terminal string) *Collector {
	if w.first == nil || start.IsZero() || duration < 0 {
		return nil
	}
	end := float64(duration) / float64(time.Millisecond)
	c := New(start, -1)
	c.data.TotalMS = end
	c.data.Terminal = terminal
	c.data.Events = cloneEvents(w.first)
	c.data.FinalResponseAttempt = 1
	c.data.Attempts = []Attempt{{
		Number: 1, Kind: "egress", AccountID: account, ProxyID: proxy, EndMS: &end,
		Route:    transportdiag.Route{Downstream: "websocket", Upstream: "websocket", Mode: mode, Endpoint: "responses"},
		Terminal: terminal, Events: c.data.Events,
	}}
	c.finished = true
	return c
}
