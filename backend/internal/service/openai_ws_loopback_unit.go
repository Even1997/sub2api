//go:build unit

package service

import (
	"context"
	"fmt"
	"net/http"
)

// The OAuth destination is hard-coded in production. Exercise the real
// dialer, pool and wire binding against only a loopback server in unit tests.
type loopbackWSClientDialer uint16

func (p loopbackWSClientDialer) Dial(ctx context.Context, _ string, headers http.Header, _ string) (openAIWSClientConn, int, http.Header, error) {
	return newDefaultOpenAIWSClientDialer().Dial(ctx, fmt.Sprintf("ws://127.0.0.1:%d/v1/responses", p), headers, "")
}

func (s *OpenAIGatewayService) UseLoopbackWSPoolForTest(port uint16) {
	s.getOpenAIWSConnPool().setClientDialerForTest(loopbackWSClientDialer(port))
}
