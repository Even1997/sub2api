//go:build unit

package handler

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpenAIChildAffinityHTTPAcrossNodes(t *testing.T) {
	clients := issue805Redis(t)
	client := clients()
	accounts := issue715Accounts()
	accounts[0].Concurrency, accounts[1].Concurrency = 2, 2
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	started := make(chan struct{}, 4)
	upstream := &continuityHTTPUpstream{reply: func(n int) (*http.Response, error) {
		if n <= 4 {
			started <- struct{}{}
			<-ctx.Done()
		}
		return continuityHTTPCompleted(n, `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"continued"}]}`), nil
	}}
	cache := repository.NewGatewayCache(client)
	const parent = "parent-thread"
	key := "openai:" + service.DeriveSessionHashFromSeed(parent)
	require.NoError(t, cache.SetSessionAccountID(t.Context(), 3132, key, accounts[0].ID, time.Hour))
	thread := func(name string) func(*gin.Context) {
		return func(c *gin.Context) {
			c.Request.Header.Set("session_id", name)
			c.Request.Header.Set("thread-id", name)
			if name != parent {
				c.Request.Header.Set("x-openai-subagent", "worker")
				c.Request.Header.Set("x-codex-parent-thread-id", parent)
			}
		}
	}
	slots := repository.NewConcurrencyCache(client, 5, 60)
	first := newOpenAIResponsesFailoverTestHandlerWithConcurrency(t, upstream, cache, nil, nil, service.NewConcurrencyService(slots), accounts...)
	first.cfg.Gateway.OpenAIAgentDispatchMode = "enforce"
	first.cfg.Gateway.Scheduling.LoadBatchEnabled = true
	first.cfg.Gateway.OpenAIScheduler.StickyEscapeEnabled = true
	input := continuityGoal + "," + issue715Agent
	// Hold all four upstream requests open. Even identical envelopes belong
	// to distinct child sessions. No slot is free until all four are routed.
	for _, name := range []string{parent, "one", "two", "three"} {
		body := input
		if name == parent {
			body = continuityGoal
		}
		wg.Go(func() {
			reply := httpContinuityRequest(t, first, true, body, thread(name))
			if reply.Code != http.StatusOK {
				t.Errorf("%s returned %d: %s", name, reply.Code, reply.Body.String())
				cancel()
			}
		})
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatalf("%s never reached upstream", name)
		}
	}
	for _, id := range []int64{1, 2} {
		count, err := slots.GetAccountConcurrency(t.Context(), id)
		require.NoError(t, err)
		require.Equal(t, 2, count)
	}
	cancel()
	wg.Wait()
	require.Len(t, issue805Owners(t, client), 3)
	// All slots are now free, including the parent. Resume on a fresh node.
	next, _ := newHTTPContinuity(t, clients(), upstream, httpContinuityPolicy, accounts...)
	next.cfg.Gateway.OpenAIAgentDispatchMode = "enforce"
	for _, name := range []string{"one", "two", "three"} {
		reply := httpContinuityRequest(t, next, true, input, thread(name))
		require.Equal(t, http.StatusOK, reply.Code, reply.Body.String())
	}
	require.Equal(t, []int64{1, 1, 2, 2, 1, 2, 2}, upstream.ids)
	require.Contains(t, upstream.bodies[6], "fixture-task-reference-715")
	id, err := cache.GetSessionAccountID(t.Context(), 3132, key)
	require.NoError(t, err)
	require.Equal(t, int64(1), id)
}

func TestOpenAIChildAffinityHTTPCompletedHistory(t *testing.T) {
	clients := issue805Redis(t)
	for _, name := range []string{"child", "alias", "new_goal", "new_goal_alias", "plaintext", "partial_alias", "paused_alias"} {
		t.Run(name, func(t *testing.T) {
			client := clients()
			require.NoError(t, client.FlushDB(t.Context()).Err())
			accounts := issue715Accounts()
			calls, results := continuityBatch(4)
			upstream := &continuityHTTPUpstream{first: issue715Agent + "," + calls}
			first, _ := newHTTPContinuity(t, client, upstream, httpContinuityPolicy, accounts[0])
			first.cfg.Gateway.OpenAIAgentDispatchMode = "enforce"
			reply := httpContinuityRequest(t, first, true, continuityGoal)
			require.Equal(t, http.StatusOK, reply.Code, reply.Body.String())
			parent := "other-parent"
			if name == "alias" || name == "new_goal_alias" || name == "partial_alias" || name == "paused_alias" {
				parent = "continuity-http"
			}
			if name == "paused_alias" {
				accounts[0].Schedulable = false
			}
			cache := repository.NewGatewayCache(client)
			key := "openai:" + service.DeriveSessionHashFromSeed(parent)
			require.NoError(t, cache.SetSessionAccountID(t.Context(), 3132, key, accounts[1].ID, time.Hour))
			next, _ := newHTTPContinuity(t, clients(), upstream, httpContinuityPolicy, accounts...)
			next.cfg.Gateway.OpenAIAgentDispatchMode = "enforce"
			input := continuityGoal + "," + upstream.first + "," + results
			if name == "new_goal" || name == "new_goal_alias" || name == "plaintext" {
				input += `,{"role":"user","content":"Check the next build for project 473."}`
			}
			if name == "plaintext" {
				input += `,{"type":"agent_message","author":"/root","recipient":"/root/worker","content":"Read the project status for project 473."}`
			}
			if name == "partial_alias" {
				input += `,{"type":"agent_message","encrypted_content":"unobserved-task"}`
			}
			reply = httpContinuityRequest(t, next, true, input, func(c *gin.Context) {
				c.Request.Header.Set("x-openai-subagent", "worker")
				c.Request.Header.Set("x-codex-parent-thread-id", parent)
			})
			id, err := cache.GetSessionAccountID(t.Context(), 3132, key)
			require.NoError(t, err)
			require.Equal(t, accounts[1].ID, id)
			if name == "partial_alias" || name == "paused_alias" {
				require.Equal(t, http.StatusConflict, reply.Code, reply.Body.String())
				require.Equal(t, []int64{1}, upstream.ids)
				return
			}
			require.Equal(t, http.StatusOK, reply.Code, reply.Body.String())
			require.Equal(t, []int64{1, 1}, upstream.ids)
			require.Contains(t, upstream.bodies[1], "fixture-task-reference-715")
		})
	}
}

type childSlotCache struct {
	helperConcurrencyCacheStub
	queued int
}

func (s *childSlotCache) IncrementAccountWaitCount(_ context.Context, _ int64, maxWait int) (bool, error) {
	if s.queued >= maxWait {
		return false, nil
	}
	s.queued++
	return true, nil
}
func (s *childSlotCache) DecrementAccountWaitCount(context.Context, int64) error {
	s.queued--
	return nil
}

type busyPrimarySlots struct{ childSlotCache }

func (s *busyPrimarySlots) AcquireAccountSlot(_ context.Context, id int64, _ int, _ string) (bool, error) {
	return id == 2, nil
}

func TestOpenAIChildBusyResponses(t *testing.T) {
	for _, name := range []string{"queue_full", "timeout", "no_budget"} {
		t.Run(name, func(t *testing.T) {
			slots := &busyPrimarySlots{}
			slots.queued = 1
			slots.userSeq = []bool{true}
			if name == "timeout" {
				slots.queued = 0
			}
			upstream := &continuityHTTPUpstream{}
			accounts := issue715Accounts()
			accounts[0].Concurrency, accounts[1].Concurrency = 1, 1
			h := newOpenAIResponsesFailoverTestHandlerWithConcurrency(t, upstream, nil, nil, nil, service.NewConcurrencyService(slots), accounts...)
			h.cfg.Gateway.Scheduling.FallbackMaxWaiting = 1
			h.cfg.Gateway.Scheduling.FallbackWaitTimeout = time.Millisecond
			if name == "no_budget" {
				h.maxAccountSwitches = 0
			}
			reply := httpContinuityRequest(t, h, true, continuityGoal)
			if name == "no_budget" {
				require.Equal(t, http.StatusTooManyRequests, reply.Code)
				require.Empty(t, upstream.ids)
				return
			}
			require.Equal(t, http.StatusOK, reply.Code, reply.Body.String())
			require.Equal(t, []int64{2}, upstream.ids)
		})
	}
}

func TestOpenAIChildAffinityWSWait(t *testing.T) {
	for _, tc := range []string{"first", "subsequent", "full", "timeout", "ordinary"} {
		t.Run(tc, func(t *testing.T) {
			cache := &childSlotCache{}
			cache.accountSeq = []bool{false, true}
			h := &OpenAIGatewayHandler{cfg: &config.Config{}, concurrencyHelper: NewConcurrencyHelper(service.NewConcurrencyService(cache), SSEPingFormatComment, time.Millisecond)}
			h.cfg.Gateway.Scheduling.StickySessionMaxWaiting = 1
			h.cfg.Gateway.Scheduling.StickySessionWaitTimeout = time.Second
			plan := &service.AccountWaitPlan{MaxWaiting: 1, Timeout: time.Second}
			switch tc {
			case "subsequent":
				plan = nil
			case "timeout":
				plan.Timeout = time.Millisecond
			case "full":
				cache.queued = 1
			}
			count := cache.queued
			body := []byte(`{"model":"gpt-6.3-astra","input":[` + issue715Agent + `]}`)
			c, _ := newIssue715Context(t, string(body))
			service.SetOpenAIWSRecoveryPrincipal(c, 100, 99)
			if tc != "ordinary" {
				c.Request.Header.Set("x-openai-subagent", "worker")
				c.Request.Header.Set("x-codex-parent-thread-id", "parent")
			}
			gateway := newOpenAIResponsesFailoverTestHandlerWithCache(t, &continuityHTTPUpstream{}, nil, issue715Accounts()...)
			gateway.cfg.Gateway.OpenAIAgentDispatchMode = "enforce"
			ctx := service.WithOpenAIGuardianParentAffinity(t.Context(), c, body, "gpt-6.3-astra")
			ctx = gateway.gatewayService.WithOpenAIWSAgentRecovery(ctx, c, body, "child", "gpt-6.3-astra")
			release, ok, err := h.acquireWSAccountSlot(ctx, c, 2, 2, plan)
			require.NoError(t, err)
			require.Equal(t, count, cache.queued)
			if tc == "first" || tc == "subsequent" {
				require.True(t, ok)
				require.NotNil(t, release)
				release()
				require.Equal(t, 1, cache.accountReleaseCalls)
				return
			}
			require.False(t, ok)
			require.Nil(t, release)
			require.Equal(t, 1, cache.accountAcquireCalls)
		})
	}
}
