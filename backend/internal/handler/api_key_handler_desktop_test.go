package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	servermiddleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAPIKeyHandlerUpdateGroupRejectsInvalidDesktopInput(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(string(servermiddleware.ContextKeyUser), servermiddleware.AuthSubject{UserID: 7})
		c.Next()
	})
	router.PUT("/desktop/keys/:id/group", (&APIKeyHandler{}).UpdateGroup)

	for _, test := range []struct {
		name string
		id   string
		body string
	}{
		{name: "invalid key id", id: "invalid", body: `{"group_id":1}`},
		{name: "missing group", id: "1", body: `{}`},
		{name: "zero group", id: "1", body: `{"group_id":0}`},
		{name: "negative group", id: "1", body: `{"group_id":-1}`},
		{name: "non numeric group", id: "1", body: `{"group_id":"1"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPut, "/desktop/keys/"+test.id+"/group", strings.NewReader(test.body))
			req.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()

			router.ServeHTTP(response, req)

			require.Equal(t, http.StatusBadRequest, response.Code)
		})
	}
}

func TestAPIKeyHandlerUpdateGroupRequiresAuthentication(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.PUT("/desktop/keys/:id/group", (&APIKeyHandler{}).UpdateGroup)

	req := httptest.NewRequest(http.MethodPut, "/desktop/keys/1/group", strings.NewReader(`{"group_id":2}`))
	req.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()

	router.ServeHTTP(response, req)

	require.Equal(t, http.StatusUnauthorized, response.Code)
}

type desktopGroups struct{ service.GroupRepository }

func (*desktopGroups) ListActive(context.Context) ([]service.Group, error) {
	return []service.Group{
		{ID: 1, Platform: "openai", Status: "active", SubscriptionType: "standard"},
		{ID: 2, Platform: "openai", Status: "active", IsExclusive: true},
		{ID: 3, Platform: "openai", Status: "active", SubscriptionType: "subscription"},
		{ID: 4, Platform: "anthropic", Status: "active"},
		{ID: 5, Platform: "openai", Status: "disabled"},
	}, nil
}
func (g *desktopGroups) GetByID(ctx context.Context, id int64) (*service.Group, error) {
	groups, _ := g.ListActive(ctx)
	return &groups[id-1], nil
}

type desktopSubs struct {
	service.UserSubscriptionRepository
}

func (*desktopSubs) ListActiveByUserID(context.Context, int64) ([]service.UserSubscription, error) {
	return []service.UserSubscription{{GroupID: 3}}, nil
}

func TestCreateDesktopKey(t *testing.T) {
	repo := &modelPolicyUserKeyRepository{}
	h := NewAPIKeyHandler(service.NewAPIKeyService(repo, &modelPolicyUserRepository{}, &desktopGroups{}, &desktopSubs{}, nil, nil, &config.Config{}))
	service.SetDefaultIdempotencyCoordinator(service.NewIdempotencyCoordinator(newUserMemoryIdempotencyRepoStub(), service.DefaultIdempotencyConfig()))
	t.Cleanup(func() { service.SetDefaultIdempotencyCoordinator(nil) })
	r := gin.New()
	r.POST("/anonymous", h.CreateDesktop)
	r.POST("/keys", withUserSubject(2), h.CreateDesktop)
	call := func(path, body, nonce string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", nonce)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}
	const input = `{"group_id":1,"custom_key":"should-not-be-used","user_id":100,"quota":999,"group_ids":[1,2]}`
	require.Equal(t, 401, call("/anonymous", input, "once").Code)
	require.Equal(t, 400, call("/keys", input, "").Code)
	require.Equal(t, 400, call("/keys", `{"group_id":-1}`, "once").Code)
	for _, id := range []string{"2", "3", "4", "5", "10"} {
		require.Equal(t, 403, call("/keys", `{"group_id":`+id+`}`, "once").Code)
	}
	require.Nil(t, repo.key)
	rec := call("/keys", input, "once")
	require.Equal(t, 200, rec.Code, rec.Body.String())
	require.NotNil(t, repo.key)
	require.Equal(t, int64(2), repo.key.UserID)
	require.Equal(t, []int64{1}, repo.key.GroupIDs)
	require.Zero(t, repo.key.Quota)
	require.True(t, strings.HasPrefix(repo.key.Key, "sk-"))
	require.NotContains(t, rec.Body.String(), repo.key.Key)
	require.Contains(t, rec.Body.String(), `"id":10`)
	require.Equal(t, "true", call("/keys", input, "once").Header().Get("X-Idempotency-Replayed"))
}
