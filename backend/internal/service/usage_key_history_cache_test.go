package service

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/stretchr/testify/require"
)

type displayStatsStub struct {
	UsageLogRepository
	calls   atomic.Int32
	release chan struct{}
}

func TestKeyDashboardBacksOffAfterDeadlineAndCanRetry(t *testing.T) {
	r := &displayStatsStub{release: make(chan struct{})}
	s := NewUsageService(r, nil, nil, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err := s.GetAPIKeyDashboardStats(ctx, 5)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	_, err = s.GetAPIKeyDashboardStats(context.Background(), 5)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Equal(t, int32(1), r.calls.Load())
	s.dashboardMu.Lock()
	s.dashboardCache[5].until = time.Now().Add(-time.Second)
	s.dashboardMu.Unlock()
	close(r.release)
	stats, err := s.GetAPIKeyDashboardStats(context.Background(), 5)
	require.NoError(t, err)
	require.Equal(t, int64(5), stats.TotalRequests)
	require.Equal(t, int32(2), r.calls.Load())
}

func (r *displayStatsStub) GetAPIKeyDashboardStats(ctx context.Context, id int64) (*usagestats.UserDashboardStats, error) {
	r.calls.Add(1)
	select {
	case <-r.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return &usagestats.UserDashboardStats{TotalRequests: id}, nil
}
func TestKeyDashboardCoalescesAndIsolatesCollidingKeys(t *testing.T) {
	r := &displayStatsStub{release: make(chan struct{})}
	s := NewUsageService(r, nil, nil, nil)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			stats, e := s.GetAPIKeyDashboardStats(context.Background(), 5)
			if e != nil || stats == nil || stats.TotalRequests != 5 {
				t.Errorf("unexpected result %v %v", stats, e)
			}
		})
	}
	require.Eventually(t, func() bool { return r.calls.Load() > 0 }, time.Second, time.Millisecond)
	close(r.release)
	wg.Wait()
	require.Equal(t, int32(1), r.calls.Load())
	for _, id := range []int64{1029, 5} {
		stats, err := s.GetAPIKeyDashboardStats(context.Background(), id)
		require.NoError(t, err)
		require.Equal(t, id, stats.TotalRequests)
	}
	require.Equal(t, int32(3), r.calls.Load())
}
