package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/metadata"
)

func TestResponsesWSNegotiation(t *testing.T) {
	s := newTransportService()
	info, err := s.GetInfo(t.Context(), &pluginv1.GetInfoRequest{})
	require.NoError(t, err)
	require.Contains(t, info.Capabilities, pluginv1.ResponsesWSUpgrade)
	require.Contains(t, info.Capabilities, capabilityID)
	health, err := s.Health(t.Context(), nil)
	require.NoError(t, err)
	require.True(t, json.Valid([]byte(health.StatusJson)))
	require.JSONEq(t, `{"responses_ws_supported":true,"responses_ws_active":0,"responses_ws_upgrades":0}`, health.StatusJson)
}

func TestResponsesWSRejectsInvalidUpgrade(t *testing.T) {
	for _, scenario := range []string{"disabled", "other_url", "override_host", "http", "body", "missing_key", "invalid_proxy", "wrong_mode", "other_account", "other_method"} {
		t.Run(scenario, func(t *testing.T) {
			s := newTransportService()
			s.enabled.Store(scenario != "disabled")
			start := &pluginv1.ForwardRequestStart{RequestId: "test", AccountId: 1, Platform: "openai", AccountType: "oauth", Method: "GET", Url: "https://chatgpt.com/backend-api/codex/responses",
				Headers: headersToPlugin(http.Header{"Connection": {"Upgrade"}, "Upgrade": {"websocket"}, "Sec-Websocket-Version": {"13"}, "Sec-Websocket-Key": {"nonce"}})}
			mode := pluginv1.ResponsesWSUpgrade
			want := "INVALID_REQUEST"
			switch scenario {
			case "disabled":
				want = "TRANSPORT_DISABLED"
			case "other_url":
				start.Url = "https://example.org/"
			case "override_host":
				start.Host = "example.org"
			case "http":
				start.Url = "http://chatgpt.com/backend-api/codex/responses"
			case "body":
				start.HasBody = true
			case "other_method":
				start.Method = "POST"
			case "missing_key":
				delete(start.Headers, "Sec-Websocket-Key")
			case "invalid_proxy":
				start.ProxyUrl = "ftp://invalid"
				want = "INVALID_PROXY"
			case "wrong_mode":
				mode = "unsupported"
			case "other_account":
				start.AccountType = "apikey"
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			st := &fakeForwardStream{ctx: metadata.NewIncomingContext(ctx, metadata.Pairs(pluginv1.ForwardModeKey, mode)), requests: []*pluginv1.ForwardRequest{{Frame: &pluginv1.ForwardRequest_Start{Start: start}}}}
			require.NoError(t, s.Forward(st))
			require.Len(t, st.responses, 1)
			require.Equal(t, want, st.responses[0].GetError().GetCode())
			require.Zero(t, s.wsUpgrades.Load())
		})
	}
}
