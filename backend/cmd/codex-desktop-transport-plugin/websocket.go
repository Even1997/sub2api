package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"golang.org/x/net/proxy"
	"google.golang.org/grpc"
)

type upgradeStream = grpc.BidiStreamingServer[pluginv1.ForwardRequest, pluginv1.ForwardResponse]

// This extension only upgrades the host's fixed OAuth Responses endpoint.
// net/http owns certificate verification, the 101 socket and buffered bytes.
func (s *transportService) forwardResponsesWS(stream upgradeStream, start *pluginv1.ForwardRequestStart) error {
	if start.Method != http.MethodGet || start.Url != "https://chatgpt.com/backend-api/codex/responses" ||
		(start.Host != "" && start.Host != "chatgpt.com") || start.AccountId <= 0 || start.HasBody || start.ContentLength != 0 {
		return sendTransportError(stream, "INVALID_REQUEST", "invalid Responses WebSocket target", false)
	}
	req, _, _, err := requestFromStart(stream.Context(), start)
	if err != nil || !strings.EqualFold(req.Header.Get("Upgrade"), "websocket") ||
		!strings.EqualFold(req.Header.Get("Connection"), "Upgrade") || req.Header.Get("Sec-WebSocket-Version") != "13" ||
		req.Header.Get("Sec-WebSocket-Key") == "" {
		return sendTransportError(stream, "INVALID_REQUEST", "invalid WebSocket handshake", false)
	}
	dialer, err := buildProxyDialer(start.ProxyUrl)
	cd, ok := dialer.(proxy.ContextDialer)
	if err != nil || !ok {
		return sendTransportError(stream, "INVALID_PROXY", "invalid WebSocket proxy", false)
	}
	tr := &http.Transport{DialContext: cd.DialContext, DisableCompression: true, MaxResponseHeaderBytes: 1 << 20}
	defer tr.CloseIdleConnections()
	return s.relayResponsesWS(stream, req, tr)
}

func (s *transportService) relayResponsesWS(stream upgradeStream, req *http.Request, tr http.RoundTripper) error {
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return sendTransportError(stream, "WS_HANDSHAKE_FAILED", "WebSocket handshake failed", false)
	}
	defer resp.Body.Close()
	if err := stream.Send(&pluginv1.ForwardResponse{Frame: &pluginv1.ForwardResponse_Start{Start: &pluginv1.ForwardResponseStart{
		StatusCode: int32(resp.StatusCode), Status: resp.Status, Headers: headersToPlugin(resp.Header), Protocol: resp.Proto, ProtocolMajor: int32(resp.ProtoMajor), ProtocolMinor: int32(resp.ProtoMinor), ContentLength: resp.ContentLength,
	}}}); err != nil {
		return err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		// A refusal is never a tunnel. Preserve status and headers, not an
		// arbitrary upstream error body or redirect.
		return nil
	}
	conn, ok := resp.Body.(io.ReadWriteCloser)
	if !ok {
		return errors.New("invalid WebSocket upgrade response")
	}
	s.wsUpgrades.Add(1)
	s.wsActive.Add(1)
	defer s.wsActive.Add(-1)
	stop := context.AfterFunc(stream.Context(), func() { _ = conn.Close() })
	defer stop()
	// Returning cancels a blocked Recv. Either half closing interrupts its peer.
	go func() {
		defer conn.Close()
		for {
			frame, err := stream.Recv()
			if err != nil {
				return
			}
			chunk := frame.GetBodyChunk()
			if len(chunk) == 0 || len(chunk) > 256<<10 {
				return
			}
			if n, err := conn.Write(chunk); err != nil || n != len(chunk) {
				return
			}
		}
	}()
	buf := make([]byte, 32<<10)
	for {
		n, err := conn.Read(buf)
		if n > 0 {
			if sendErr := stream.Send(&pluginv1.ForwardResponse{Frame: &pluginv1.ForwardResponse_BodyChunk{BodyChunk: append([]byte(nil), buf[:n]...)}}); sendErr != nil {
				return sendErr
			}
		}
		if err != nil {
			return nil
		}
	}
}
