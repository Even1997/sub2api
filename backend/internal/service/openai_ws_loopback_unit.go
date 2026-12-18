//go:build unit

package service

import (
	"context"
	"fmt"
	"net/http"

	hcplugin "github.com/hashicorp/go-plugin"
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
