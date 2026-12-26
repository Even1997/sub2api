//go:build unit

package service

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	hcplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
)

// The OAuth destination is hard-coded in production. Exercise the real
// dialer, pool and wire binding against only a loopback server in unit tests.
type loopbackWSClientDialer uint16

func (p loopbackWSClientDialer) Dial(ctx context.Context, _ string, headers http.Header, _ string) (openAIWSClientConn, int, http.Header, error) {
	// This fixture tests gateway policy against a loopback origin without a plugin process.
	ctx = context.WithValue(ctx, desktopWSContextKey{}, (*pluginRoute)(nil))
	return newDefaultOpenAIWSClientDialer().Dial(ctx, fmt.Sprintf("ws://127.0.0.1:%d/v1/responses", p), headers, "")
}

func (s *OpenAIGatewayService) UseDesktopWSForTest() {
	rt := &pluginRuntime{wsUpgrade: true, client: &hcplugin.Client{}, installation: &PluginInstallation{
		PluginKey: codexDesktopTransportPluginID, Manifest: PluginManifest{ID: codexDesktopTransportPluginID}, SignatureStatus: PluginSignatureTrusted,
	}}
	rt.configEnabled.Store(true)
	s.pluginManager = &PluginManager{cfg: s.cfg}
	s.pluginManager.route.Store(&pluginRoute{pluginID: 1, rolloutPercent: 100, runtime: rt})
	s.cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
	s.cfg.Plugins.CodexDesktopNativeWS = true
}

func (s *OpenAIGatewayService) UseLoopbackWSPoolForTest(port uint16) {
	s.getOpenAIWSConnPool().setClientDialerForTest(loopbackWSClientDialer(port))
}

// An HTTP client can enter through accelerated WS and continue via the same
// Desktop plugin's HTTP binding. Exercise its real request framing offline.
func (s *OpenAIGatewayService) UseDesktopHTTPForTest(record func(int64, string), response string) {
	s.pluginManager.route.Load().runtime.api = &loopbackDesktopHTTP{record: record, response: response}
}

type loopbackDesktopHTTP struct {
	pluginv1.TransportPluginClient
	record   func(int64, string)
	response string
}

func (p *loopbackDesktopHTTP) Forward(ctx context.Context, _ ...grpc.CallOption) (pluginv1.TransportPlugin_ForwardClient, error) {
	return &loopbackDesktopStream{ctx: ctx, record: p.record, ready: make(chan struct{}), frames: []*pluginv1.ForwardResponse{
		{Frame: &pluginv1.ForwardResponse_Start{Start: &pluginv1.ForwardResponseStart{StatusCode: 200, Headers: headersToPlugin(http.Header{"Content-Type": {"text/event-stream"}})}}},
		{Frame: &pluginv1.ForwardResponse_BodyChunk{BodyChunk: []byte(p.response)}},
		{Frame: &pluginv1.ForwardResponse_End{End: &pluginv1.ForwardResponseEnd{}}},
	}}, nil
}

type loopbackDesktopStream struct {
	pluginv1.TransportPlugin_ForwardClient
	ctx     context.Context
	record  func(int64, string)
	account int64
	body    strings.Builder
	ready   chan struct{}
	frames  []*pluginv1.ForwardResponse
}

func (s *loopbackDesktopStream) Context() context.Context { return s.ctx }
func (s *loopbackDesktopStream) Send(f *pluginv1.ForwardRequest) error {
	if start := f.GetStart(); start != nil {
		s.account = start.AccountId
	}
	_, err := s.body.Write(f.GetBodyChunk())
	return err
}
func (s *loopbackDesktopStream) CloseSend() error {
	s.record(s.account, s.body.String())
	close(s.ready)
	return nil
}
func (s *loopbackDesktopStream) Recv() (*pluginv1.ForwardResponse, error) {
	select {
	case <-s.ready:
	case <-s.ctx.Done():
		return nil, s.ctx.Err()
	}
	if len(s.frames) == 0 {
		return nil, io.EOF
	}
	f := s.frames[0]
	s.frames = s.frames[1:]
	return f, nil
}
