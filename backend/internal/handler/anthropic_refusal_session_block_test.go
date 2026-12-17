//go:build unit

package handler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type refusalHandlerCache struct {
	service.GatewayCache
	service.CyberSessionBlockStore
	blocked string
	lookups []string
}

func (cache *refusalHandlerCache) FindCyberSessionBlocked(_ context.Context, keys []string) (string, error) {
	cache.lookups = append(cache.lookups, keys[0])
	if keys[0] == cache.blocked {
		return cache.blocked, nil
	}
	return "", nil
}

func (cache *refusalHandlerCache) SetCyberSessionBlocked(_ context.Context, _ string, keys []string, _ time.Duration) error {
	cache.blocked = keys[0]
	return nil
}

func TestAnthropicRefusalMessagesRechecksAfterSlotAndBeforeForward(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, scenario := range []string{"blocked_during_wait", "blocked_after_ping", "blocked_by_upstream"} {
		t.Run(scenario, func(t *testing.T) {
			cfg := &config.Config{RunMode: config.RunModeSimple}
			group := &service.Group{ID: 51, Hydrated: true, Platform: service.PlatformAnthropic, Status: service.StatusActive}
			account := &service.Account{
				ID: 52, Platform: service.PlatformAnthropic, Type: service.AccountTypeOAuth,
				Status: service.StatusActive, Schedulable: true, Concurrency: 1,
				Credentials:   map[string]any{"access_token": "test-token"},
				AccountGroups: []service.AccountGroup{{AccountID: 52, GroupID: group.ID}},
			}
			cache := &refusalHandlerCache{}
			slots := &gatewayMessagesSlotCache{}
			upstream := &refusalUpstream{responses: map[int64]func() *http.Response{
				account.ID: func() *http.Response {
					return &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{},
						Body: io.NopCloser(strings.NewReader(`{"error":{"message":"This session is blocked after a refusal or fallback"}}`))}
				},
			}}
			settings := service.NewSettingService(&contentModerationHandlerSettingRepo{values: map[string]string{
				service.SettingKeyCyberSessionBlockEnabled: "true",
			}}, cfg)
			snapshot := service.NewSchedulerSnapshotService(&fakeSchedulerCache{accounts: []*service.Account{account}}, nil, nil, nil, nil)
			concurrency := service.NewConcurrencyService(slots)
			gateway := service.NewGatewayService(
				nil, &fakeGroupRepo{group: group}, nil, nil, nil, nil, nil, cache, cfg,
				snapshot, concurrency, nil, nil, nil, nil, upstream,
				nil, nil, nil, nil, nil, settings, nil, nil, nil, nil, nil, nil,
			)
			billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
			t.Cleanup(billing.Stop)
			handler := &GatewayHandler{gatewayService: gateway, billingCacheService: billing, cfg: cfg,
				concurrencyHelper: NewConcurrencyHelper(concurrency, SSEPingFormatClaude, 0)}
			key := &service.APIKey{ID: 53, UserID: 54, GroupID: &group.ID, Group: group, User: &service.User{ID: 54, Balance: 100}}
			body := `{"model":"claude-sonnet-4-5","max_tokens":16,"messages":[{"role":"user","content":"hello"}]}`
			if scenario == "blocked_after_ping" {
				body = strings.Replace(body, `"max_tokens"`, `"stream":true,"max_tokens"`, 1)
			}
			for attempt := range 2 {
				recorder := httptest.NewRecorder()
				request, _ := gin.CreateTestContext(recorder)
				request.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
				request.Set(string(middleware.ContextKeyAPIKey), key)
				request.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: key.UserID})
				if scenario != "blocked_by_upstream" {
					slots.before = func() {
						require.Len(t, cache.lookups, 1)
						cache.blocked = cache.lookups[0]
						if scenario == "blocked_after_ping" {
							request.SSEvent("ping", gin.H{"type": "ping"})
							request.Writer.Flush()
						}
					}
				}
				handler.Messages(request)
				if scenario == "blocked_after_ping" && attempt == 0 {
					require.Equal(t, http.StatusOK, recorder.Code)
					require.Contains(t, recorder.Body.String(), "event:error")
				} else {
					require.Equal(t, http.StatusForbidden, recorder.Code, recorder.Body.String())
				}
				require.Contains(t, recorder.Body.String(), "session_blocked_after_refusal")
			}
			require.NotEmpty(t, cache.blocked)
			require.Equal(t, []string{cache.blocked, cache.blocked, cache.blocked}, cache.lookups)
			require.Zero(t, slots.active)
			require.Equal(t, 1, slots.releases)
			if scenario != "blocked_by_upstream" {
				require.Empty(t, upstream.seen)
			} else {
				require.Equal(t, []int64{account.ID}, upstream.seen)
			}
		})
	}
}

func (s *refusalHandlerCache) GetSessionAccountID(context.Context, int64, string) (int64, error) {
	return 0, nil
}
func (s *refusalHandlerCache) SetSessionAccountID(context.Context, int64, string, int64, time.Duration) error {
	return nil
}
func (s *refusalHandlerCache) RefreshSessionTTL(context.Context, int64, string, time.Duration) error {
	return nil
}
func (s *refusalHandlerCache) DeleteSessionAccountID(context.Context, int64, string) error {
	return nil
}

type refusalUpstream struct {
	service.HTTPUpstream
	responses map[int64]func() *http.Response
	seen      []int64
}

func (u *refusalUpstream) Do(_ *http.Request, _ string, id int64, _ int) (*http.Response, error) {
	u.seen = append(u.seen, id)
	return u.responses[id](), nil
}

type gatewayMessagesSlotCache struct {
	fakeConcurrencyCache
	id       int64
	limit    int
	active   int
	releases int
	before   func()
}

func (s *gatewayMessagesSlotCache) AcquireAccountSlot(_ context.Context, id int64, limit int, _ string) (bool, error) {
	s.id, s.limit = id, limit
	s.active++
	if s.before != nil {
		s.before()
	}
	return true, nil
}

func (s *gatewayMessagesSlotCache) ReleaseAccountSlot(context.Context, int64, string) error {
	s.active--
	s.releases++
	return nil
}

func (u *refusalUpstream) DoWithTLS(req *http.Request, proxy string, id int64, limit int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, id, limit)
}
