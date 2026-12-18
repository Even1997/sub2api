package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"google.golang.org/grpc/metadata"
)

var errDesktopWSUnavailable = errors.New("desktop WebSocket transport unavailable")

type desktopWSBinding struct {
	manager *PluginManager
	route   *pluginRoute
}

func (b desktopWSBinding) valid(a *Account) bool {
	return b.route == nil || (b.manager.openAIOAuthRoute(a) == b.route && b.route.desktopTransportReady())
}

type desktopWSContextKey struct{}

type desktopWSUpgradeTransport struct {
	route     *pluginRoute
	accountID int64
	proxy     string
}

// coder/websocket still owns frame validation, compression, control frames
// and timeouts. Only the upgraded socket is carried by the plugin RPC.
func (t desktopWSUpgradeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Context().Err() != nil || req.Method != http.MethodGet || req.URL.String() != chatgptCodexURL || t.accountID <= 0 || !t.route.desktopTransportReady() {
		return nil, errDesktopWSUnavailable
	}
	rt := t.route.runtime
	if !rt.beginRequest() {
		return nil, errDesktopWSUnavailable
	}
	// The dial context expires after acquisition. Tie the RPC to the socket
	// instead, forwarding dial cancellation only through the handshake.
	ctx, cancel := context.WithCancel(context.Background())
	stop := context.AfterFunc(req.Context(), cancel)
	conn := &desktopWSStream{cancel: cancel, done: rt.finishRequest}
	owned := true
	defer func() {
		stop()
		if owned {
			_ = conn.Close()
		}
	}()
	ctx = metadata.AppendToOutgoingContext(ctx, pluginv1.ForwardModeKey, pluginv1.ResponsesWSUpgrade)
	stream, err := rt.api.Forward(ctx)
	if err != nil {
		return nil, errDesktopWSUnavailable
	}
	conn.stream = stream
	start := &pluginv1.ForwardRequestStart{
		RequestId: strconv.FormatInt(time.Now().UnixNano(), 36), Method: req.Method, Url: req.URL.String(), Host: req.Host,
		Headers: headersToPlugin(req.Header), ProxyUrl: t.proxy, AccountId: t.accountID, Platform: PlatformOpenAI, AccountType: AccountTypeOAuth,
	}
	if err := stream.Send(&pluginv1.ForwardRequest{Frame: &pluginv1.ForwardRequest_Start{Start: start}}); err != nil {
		return nil, errDesktopWSUnavailable
	}
	first, err := stream.Recv()
	if err != nil || first.GetStart() == nil {
		return nil, errDesktopWSUnavailable
	}
	h := first.GetStart()
	if h.StatusCode < 100 || h.StatusCode > 599 {
		return nil, errDesktopWSUnavailable
	}
	resp := &http.Response{StatusCode: int(h.StatusCode), Status: h.Status, Proto: h.Protocol, ProtoMajor: int(h.ProtocolMajor), ProtoMinor: int(h.ProtocolMinor),
		Request: req, Header: headersFromPlugin(h.Headers), Body: http.NoBody}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		return resp, nil
	}
	if !stop() || req.Context().Err() != nil {
		return nil, errDesktopWSUnavailable
	}
	resp.Body = conn
	owned = false
	return resp, nil
}

type desktopWSStream struct {
	stream  pluginv1.TransportPlugin_ForwardClient
	cancel  context.CancelFunc
	done    func()
	once    sync.Once
	pending []byte
}

func (s *desktopWSStream) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if len(s.pending) == 0 {
		frame, err := s.stream.Recv()
		if err != nil || len(frame.GetBodyChunk()) == 0 {
			_ = s.Close()
			return 0, io.ErrUnexpectedEOF
		}
		s.pending = frame.GetBodyChunk()
	}
	n := copy(p, s.pending)
	s.pending = s.pending[n:]
	return n, nil
}

func (s *desktopWSStream) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		n := min(len(p), pluginBodyChunkSize)
		chunk := append([]byte(nil), p[:n]...)
		if err := s.stream.Send(&pluginv1.ForwardRequest{Frame: &pluginv1.ForwardRequest_BodyChunk{BodyChunk: chunk}}); err != nil {
			_ = s.Close()
			return written, io.ErrClosedPipe
		}
		written += n
		p = p[n:]
	}
	return written, nil
}

func (s *desktopWSStream) Close() error {
	s.once.Do(func() { s.cancel(); s.done() })
	return nil
}
