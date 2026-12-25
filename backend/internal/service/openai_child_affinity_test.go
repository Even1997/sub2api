//go:build unit

package service

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestOpenAIChildAffinityAfterCapacityEscape(t *testing.T) {
	for _, tc := range []string{
		"continue", "owner_full", "rate_limit", "overload", "expired", "verified_parent", "lost_before_send",
		"conflict", "paused", "strict", "no_principal", "partial", "other_group", "alias", "metadata", "conversation",
	} {
		t.Run(tc, func(t *testing.T) {
			f := newStickyEscapeRebindFixture()
			for i := range f.accounts {
				f.accounts[i].Concurrency = 2
				f.accounts[i].Credentials = map[string]any{"plan_type": "team", "access_token": "fixture"}
			}
			parent, owner := &f.accounts[0], &f.accounts[1]
			const model = "gpt-6-astra"
			child := "child-session"
			parentHash := DeriveSessionHashFromSeed("parent-thread")
			if tc == "alias" {
				child = parentHash
			}
			f.cache.sessionBindings["openai:"+parentHash] = parent.ID
			s := f.service
			s.cfg.Gateway.OpenAIAgentDispatchMode = "enforce"
			s.settingService = dispatchTestService().settingService
			s.rateLimitService = newOpenAIAdvancedSchedulerRateLimitService("true", "false")
			c, _ := newTurnStateTestContext(t, 715, child)
			c.Set("api_key", &APIKey{ID: 715, GroupID: f.request.GroupID})
			if tc != "no_principal" {
				SetOpenAIWSRecoveryPrincipal(c, 42, 715)
			}
			c.Request.Header.Set("x-openai-subagent", "worker")
			c.Request.Header.Set("x-codex-parent-thread-id", "parent-thread")
			turn := func(body []byte) context.Context {
				ctx := WithOpenAIGuardianParentAffinity(context.Background(), c, body, model)
				return s.WithOpenAIAgentMessageRecovery(ctx, c, body, child, model)
			}
			selectAccount := func(ctx context.Context) (*AccountSelectionResult, error) {
				sel, _, err := s.SelectAccountWithScheduler(ctx, f.request.GroupID, "", child, model, nil, OpenAIUpstreamTransportHTTPSSE, false)
				return sel, err
			}

			first := dispatchTestBody(dispatchTestGoal, dispatchTestOne)
			ctx := turn(first)
			sel, err := selectAccount(ctx)
			require.NoError(t, err)
			require.NotNil(t, sel)
			require.True(t, sel.Acquired)
			require.Equal(t, owner.ID, sel.Account.ID)
			req, err := http.NewRequest(http.MethodPost, "https://native.example/v1/responses", bytes.NewReader(first))
			require.NoError(t, err)
			finish, err := s.prepareOpenAIAgentRecoveryAttempt(ctx, sel.Account, req)
			require.NoError(t, err)
			finish(true)
			releaseStickyEscapeRebindSelection(sel)
			f.recoverOriginalAccount()

			r := openAIAgentRecoveryFromContext(ctx)
			follow := dispatchTestBody(dispatchTestGoal, dispatchTestOne, dispatchTestResult)
			until := time.Now().Add(time.Hour)
			switch tc {
			case "owner_full":
				f.concurrency.acquireResults[owner.ID] = false
			case "rate_limit":
				owner.RateLimitResetAt = &until
			case "overload":
				owner.OverloadUntil = &until
			case "paused":
				owner.Schedulable = false
			case "other_group":
				owner.GroupIDs = []int64{*f.request.GroupID + 1}
			case "strict":
				s.cfg.Gateway.OpenAIScheduler.StrictSessionAffinityGroupIDs = []int64{*f.request.GroupID}
			case "partial":
				follow = dispatchTestBody(dispatchTestGoal, dispatchTestOne, strings.Replace(dispatchTestOne, "synthetic-A", "synthetic-B", 1))
			case "metadata":
				c.Request.Method = http.MethodPost
				SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
				follow, _ = metadataTestBodies()
			case "conversation":
				follow = bytes.Replace(follow, []byte(`"input":`), []byte(`"conversation":"provider-state","input":`), 1)
			case "expired":
				delete(s.agentMessageRecovery.bindings, r.keys[0])
				f.cache.sessionBindings["openai:"+child] = owner.ID
			case "conflict", "verified_parent":
				p := *r
				p.session = parentHash
				b := s.agentMessageRecovery.bindings[r.keys[0]]
				if tc == "conflict" {
					b.accountID = parent.ID
				} else {
					delete(s.agentMessageRecovery.bindings, r.keys[0])
				}
				s.agentMessageRecovery.bindings[p.itemKey(r.items[0])] = b
			}
			ctx = turn(follow)
			sel, err = selectAccount(ctx)
			defer releaseStickyEscapeRebindSelection(sel)
			require.Equal(t, parent.ID, f.cache.sessionBindings["openai:"+parentHash])
			switch tc {
			case "continue", "owner_full", "verified_parent", "lost_before_send", "metadata":
				require.NoError(t, err)
				require.NotNil(t, sel)
				require.Equal(t, owner.ID, sel.Account.ID)
				require.Equal(t, tc == "owner_full", sel.WaitPlan != nil)
				require.Equal(t, tc != "owner_full", sel.Acquired)
				if tc == "lost_before_send" {
					delete(s.agentMessageRecovery.bindings, r.keys[0])
					req, err := http.NewRequest(http.MethodPost, "https://native.example/v1/responses", bytes.NewReader(follow))
					require.NoError(t, err)
					_, err = s.prepareOpenAIAgentRecoveryAttempt(ctx, sel.Account, req)
					var refused *OpenAIAgentRecoveryError
					require.ErrorAs(t, err, &refused)
					require.Equal(t, "owner_delivery_unknown", refused.InternalSubreason())
				}
				return
			}
			require.Nil(t, sel)
			if tc == "strict" {
				require.ErrorIs(t, err, ErrNoAvailableAccounts)
				return
			}
			var refusal *OpenAIAgentRecoveryError
			require.ErrorAs(t, err, &refusal)
			switch tc {
			case "rate_limit", "overload":
				want := "owner_rate_limited"
				if tc == "overload" {
					want = "owner_overloaded"
				}
				require.Equal(t, want, refusal.Reason)
				require.Equal(t, owner.ID, OpenAICooldownOwner(ctx, err))
				require.Equal(t, until, refusal.RetryAt)
			case "conflict":
				require.Equal(t, "owner_conflict", refusal.Reason)
			default:
				require.Equal(t, "owner_unavailable", refusal.Reason)
				require.Zero(t, OpenAICooldownOwner(ctx, err))
				require.NotEqual(t, "unknown", refusal.InternalSubreason())
			}
		})
	}
}
