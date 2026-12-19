package routes

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type timingRouteRepo struct {
	service.UsageLogRepository
	reads []int64
}

func (r *timingRouteRepo) GetByID(_ context.Context, id int64) (*service.UsageLog, error) {
	if id == 9 {
		return nil, service.ErrUsageLogNotFound
	}
	return &service.UsageLog{ID: id}, nil
}

func (r *timingRouteRepo) RequestTimings(_ context.Context, id int64) ([]json.RawMessage, error) {
	r.reads = append(r.reads, id)
	if id == 1 {
		return []json.RawMessage{json.RawMessage(`{"trace_id":"trace-1"}`)}, nil
	}
	return []json.RawMessage{}, nil
}

func TestAdminUsageTimingRoute(t *testing.T) {
	repo := &timingRouteRepo{}
	usage := admin.NewUsageHandler(service.NewUsageService(repo, nil, nil, nil), nil, nil, nil)
	router := gin.New()
	registerUsageRoutes(router.Group("/api/v1/admin"), &handler.Handlers{Admin: &handler.AdminHandlers{Usage: usage}})
	for _, tc := range []struct {
		id     string
		status int
		body   string
	}{{"1", 200, "trace-1"}, {"2", 200, `"traces":[]`}, {"0", 400, "Invalid usage ID"}, {"abc", 400, "Invalid usage ID"}, {"9", 404, "usage log not found"}} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/admin/usage/"+tc.id+"/timing", nil))
		require.Equal(t, tc.status, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), tc.body)
	}
	require.Equal(t, []int64{1, 2}, repo.reads)
	const path = "/api/v1/admin/usage/:id/timing"
	require.False(t, middleware.ObserverAccountRouteAllowed(http.MethodGet, path))
	require.False(t, adminaccess.RouteAllowed(adminaccess.Policy{GlobalPermissions: []string{"usage.read"}}, http.MethodGet, path))
}
