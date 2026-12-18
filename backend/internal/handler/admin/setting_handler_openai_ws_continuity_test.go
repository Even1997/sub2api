package admin

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIWSContinuityAdmin(t *testing.T) {
	repo := &pr612AdminSettingRepo{settingHandlerRepoStub{values: map[string]string{service.SettingKeyOpenAI409OmitEncryptedHistoryEnabled: "true"}}}
	cfg := &config.Config{}
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.OAuthEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
	h := NewSettingHandler(service.NewSettingService(repo, cfg), nil, nil, nil, nil, nil, nil)
	request := func(method, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(method, "/api/v1/admin/settings/openai-ws-continuity", strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		if method == http.MethodGet {
			h.GetOpenAIWSContinuity(c)
		} else {
			h.UpdateOpenAIWSContinuity(c)
		}
		return rec
	}
	get := func() gjson.Result {
		rec := request(http.MethodGet, "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		return gjson.GetBytes(rec.Body.Bytes(), "data")
	}
	p := get()
	require.False(t, p.Get("turn_recovery").Bool())
	require.Equal(t, "false", p.Get("http_recovery").Raw)
	require.True(t, p.Get("http_ready").Bool())
	require.True(t, p.Get("pool_ready").Bool())
	require.False(t, p.Get("history_ready").Bool())
	require.Equal(t, "[]", p.Get("api_key_ids").Raw)
	for _, raw := range []string{`{}`, `null`, `{"http_recovery":true,"group_ids":[],"api_key_ids":[1]}`, `{"turn_recovery":true,"group_ids":[],"api_key_ids":[1]}`, `{"history_recovery":true,"group_ids":[1],"api_key_ids":[]}`, `{"group_ids":[0],"api_key_ids":[18]}`, `{"group_ids":[1],"api_key_ids":[-1]}`, `{"group_ids":[1],"api_key_ids":["sk-test"]}`} {
		rec := request(http.MethodPut, raw)
		require.Equal(t, http.StatusBadRequest, rec.Code, raw)
		require.NotContains(t, rec.Body.String(), "sk-test")
		require.Empty(t, repo.values[service.SettingKeyOpenAIWSContinuity])
	}
	cfg.Gateway.OpenAIWS.ClientHistoryRecoveryEnabled = true
	rec := request(http.MethodPut, `{"turn_recovery":true,"history_recovery":false,"group_ids":[7],"api_key_ids":[9]}`)
	require.Equal(t, http.StatusOK, rec.Code)
	p = get()
	require.True(t, p.Get("turn_recovery").Bool())
	require.True(t, p.Get("history_ready").Bool())
	require.False(t, p.Get("history_recovery").Bool())
	require.Equal(t, int64(9), p.Get("api_key_ids.0").Int())
	cfg.Runtime.WSNodeOwner.Enabled = true
	require.False(t, get().Get("pool_ready").Bool())
	cfg.Gateway.OpenAIWS.Enabled = false
	rec = request(http.MethodPut, `{"http_recovery":true,"group_ids":[7],"api_key_ids":[9]}`)
	require.Equal(t, http.StatusOK, rec.Code)
	p = get()
	require.True(t, p.Get("http_recovery").Bool())
	require.True(t, p.Get("http_ready").Bool())
	require.False(t, p.Get("pool_ready").Bool())
	require.False(t, p.Get("turn_recovery").Bool())
	repo.values[service.SettingKeyOpenAI409OmitEncryptedHistoryEnabled] = "false"
	require.False(t, get().Get("http_ready").Bool())
	rec = request(http.MethodPut, `{"turn_recovery":false,"history_recovery":false,"group_ids":[],"api_key_ids":[]}`)
	require.Equal(t, http.StatusOK, rec.Code)
	require.False(t, get().Get("turn_recovery").Bool())
}
