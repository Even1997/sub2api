package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/requesttiming"
	"github.com/Wei-Shaw/sub2api/internal/util/transportdiag"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type timingUpstream struct {
	HTTPUpstream
	plugin bool
}

func (u timingUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	const stream = `data: {"type":"response.created","response":{"id":"resp_timing"}}

data: {"type":"response.output_item.added","item":{"type":"reasoning","summary":[]}}

data: {"type":"response.output_text.delta","delta":"private-text"}

data: {"type":"response.completed","response":{"id":"resp_timing","usage":{"input_tokens":1,"output_tokens":2}}}

`
	var tr *requesttiming.Trace
	if u.plugin {
		requesttiming.SetRoute(req.Context(), transportdiag.Route{Mode: "plugin", Upstream: "plugin"})
	} else {
		req, tr = requesttiming.StartTransport(req)
	}
	resp := &http.Response{StatusCode: 200, Request: req, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(stream))}
	tr.Response(resp, nil)
	return resp, nil
}

func TestOpenAIUsageTraceFinalAttempt(t *testing.T) {
	setStreamFirstResponseForTest(t, true)
	for _, tc := range []struct {
		name                        string
		plugin, passthrough, bridge bool
	}{
		{"native", false, false, false}, {"passthrough", false, true, false},
		{"plugin", true, false, false}, {"plugin_passthrough", true, true, false},
		{"bridge", false, false, true}, {"plugin_bridge", true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: timingUpstream{plugin: tc.plugin}}
			a := &Account{ID: 12, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1}
			start := time.Now()
			collector := requesttiming.New(start, 0)
			ctx := requesttiming.With(context.Background(), collector)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest("POST", "/v1/responses", nil).WithContext(ctx)
			if tc.bridge {
				body := []byte(`{"type":"response.create","model":"gpt-5.1","stream":true,"input":"hi"}`)
				result, err := s.proxyOpenAIWSHTTPBridgeTurn(context.Background(), c, a, "test", body, len(body), "gpt-5.1", "", "", "", "", 1, func([]byte) error { return nil })
				require.NoError(t, err)
				collector = result.turnTiming
			} else {
				// Earlier failed attempt must not own the final parser's observations.
				_, failed := requesttiming.StartAttempt(c.Request, 11, 0)
				failed.Response(nil, context.DeadlineExceeded)
				req := httptest.NewRequest("POST", "https://example.test/v1/responses", strings.NewReader("{}")).WithContext(ctx)
				req.Header.Set("Authorization", "private-header")
				resp, err := s.doOpenAIUpstream(req, "", a)
				require.NoError(t, err)
				if tc.passthrough {
					_, err = s.handleStreamingResponsePassthrough(ctx, resp, c, a, start, "gpt-5.1", "gpt-5.1")
				} else {
					_, err = s.handleStreamingResponse(ctx, resp, c, a, start, "gpt-5.1", "gpt-5.1")
				}
				require.NoError(t, err)
				require.NoError(t, resp.Body.Close())
				collector.Finish(200, false)
			}
			require.NotNil(t, collector)
			var snap requesttiming.Snapshot
			collector.WhenFinished(func(d requesttiming.Snapshot) { snap = d })
			require.NotZero(t, snap.FinalResponseAttempt)
			require.Equal(t, a.ID, snap.Attempts[snap.FinalResponseAttempt-1].AccountID)
			measured := requesttiming.DeriveContentObservation(snap)
			require.Equal(t, "observed", measured.Status)
			require.NotNil(t, measured.SemanticFirstMS)
			require.NotNil(t, measured.ReasoningFirstMS)
			require.NotNil(t, measured.VisibleTextFirstMS)
			if tc.bridge {
				require.NotNil(t, measured.UpstreamEventFirstMS)
				require.Nil(t, measured.SSEEventFirstMS)
			} else {
				require.Equal(t, "first_response", snap.TTFTMode)
				require.NotContains(t, snap.Attempts[0].Events, "first_visible_text")
				require.NotNil(t, measured.SSEEventFirstMS)
			}
			if tc.plugin {
				require.Equal(t, "host_plugin_body_parser", measured.Source)
				require.Nil(t, measured.ResponseByteFirstMS)
			} else {
				require.Equal(t, "httptrace_and_typed_sse", measured.Source)
			}
			data, err := json.Marshal(snap)
			require.NoError(t, err)
			require.NotContains(t, string(data), "private-")
		})
	}
}

type timingUsageWriter struct {
	openAIRecordUsageLogRepoStub
	traces []requesttiming.Snapshot
}

func (r *timingUsageWriter) RecordRequestTiming(ctx context.Context, id string, key int64) {
	if r.lastLog.RequestID == id && r.lastLog.APIKeyID == key {
		requesttiming.From(ctx).WhenFinished(func(d requesttiming.Snapshot) { r.traces = append(r.traces, d) })
	}
}

type timingBatchWriter struct {
	timingUsageWriter
	batchErr error
}

func (r *timingBatchWriter) CreateBestEffort(_ context.Context, log *UsageLog) error {
	r.lastLog = log
	return r.batchErr
}

func TestOpenAIUsageTraceRequiresUsageWrite(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		batchErr, fallbackErr error
		writes, traces        int
	}{
		{"batch", nil, nil, 0, 1},
		{"fallback", context.DeadlineExceeded, nil, 1, 1},
		{"both_failed", context.DeadlineExceeded, context.Canceled, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &timingBatchWriter{batchErr: tc.batchErr}
			repo.err = tc.fallbackErr
			collector := requesttiming.New(time.Now(), 0)
			ctx := requesttiming.With(context.Background(), collector)
			writeUsageLogBestEffort(ctx, repo, &UsageLog{RequestID: "req", APIKeyID: 7}, "test")
			collector.Finish(200, false)
			require.Equal(t, tc.writes, repo.calls)
			require.Len(t, repo.traces, tc.traces)
		})
	}
}

func TestOpenAIUsageTraceTurnBilling(t *testing.T) {
	repo := &timingUsageWriter{}
	billing := &openAIRecordUsageBillingRepoStub{}
	s := newOpenAIRecordUsageServiceWithBillingRepoForTest(repo, billing, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
	ctx := context.WithValue(context.Background(), ctxkey.ClientRequestID, "same-connection")
	for i, id := range []string{"resp_1", "resp_2"} {
		var events requesttiming.WSTurnEvents
		events.Observe(time.Duration(i+1)*time.Millisecond, []byte(`{"type":"response.created"}`), "response.created")
		r := &OpenAIForwardResult{RequestID: id, OpenAIWSMode: true, Stream: true, Duration: time.Second,
			Usage: OpenAIUsage{InputTokens: 8, OutputTokens: 4}, Model: "gpt-5.1",
			turnTiming: events.Finish(time.Now(), time.Second, 3, 0, "ctx_pool", "completed")}
		require.NoError(t, s.RecordUsage(ctx, &OpenAIRecordUsageInput{Result: r, APIKey: &APIKey{ID: 1}, User: &User{ID: 2}, Account: &Account{ID: 3}}))
		require.Equal(t, id, billing.lastCmd.RequestID)
		require.Len(t, repo.traces, i+1)
		require.Equal(t, float64(i+1), repo.traces[i].Events["first_upstream_event"])
	}
	require.NotEqual(t, repo.traces[0].TraceID, repo.traces[1].TraceID)
	require.Equal(t, 2, billing.calls)
	require.Equal(t, 2, repo.calls)
}
