package repository

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestOpenAIHTTP2FeedbackTracksOnlyCompletedReads(t *testing.T) {
	for _, tc := range []struct {
		name string
		want bool
	}{{"lost", true}, {"broken", true}, {"cancel", false}, {"partial", true}, {"success", false}, {"other_error", false}, {"empty", false}} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{}
			cfg.Gateway.OpenAIHTTP2 = config.GatewayOpenAIHTTP2Config{Enabled: true, AllowProxyFallbackToHTTP1: true, FallbackErrorThreshold: 2, FallbackWindowSeconds: 60, FallbackTTLSeconds: 600}
			s := &httpUpstreamService{cfg: cfg}
			entry := &upstreamClientEntry{protocolMode: upstreamProtocolModeOpenAIH2, proxyKey: "http://proxy.example:1234"}
			profile := service.HTTPUpstreamProfileOpenAI
			protocol := errors.New("http2: protocol error")
			failure := func() { s.recordOpenAIHTTP2Failure(profile, entry.protocolMode, entry.proxyKey, protocol) }
			lost := errors.New("http2: client connection lost")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			req := httptest.NewRequestWithContext(ctx, http.MethodGet, "https://example.org", nil)
			r := &http.Response{Body: io.NopCloser(strings.NewReader("complete"))}
			switch tc.name {
			case "broken":
				failure()
				r.Body = io.NopCloser(iotest.ErrReader(protocol))
			case "lost", "cancel":
				r.Body = io.NopCloser(iotest.ErrReader(lost))
			case "other_error":
				r.Body = io.NopCloser(iotest.ErrReader(io.ErrUnexpectedEOF))
			case "empty":
				failure()
				r.Body = http.NoBody
			default:
				failure()
			}
			s.trackOpenAIHTTP2ReadFailures(r, req, profile, entry)
			if tc.name == "cancel" {
				cancel()
			}
			if tc.name == "partial" {
				_, _ = r.Body.Read(make([]byte, 1))
			} else {
				_, _ = io.ReadAll(r.Body)
			}
			_ = r.Body.Close()
			if tc.name == "partial" || tc.name == "success" || tc.name == "empty" {
				failure()
			}
			require.Equal(t, tc.want, s.isOpenAIHTTP2FallbackActive(entry.proxyKey))
			require.False(t, s.isOpenAIHTTP2FallbackActive("http://other.example:1234"))
		})
	}
}
