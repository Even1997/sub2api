//go:build unit

package handler

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/securityaudit"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const (
	httpContinuityPolicy = `{"http_recovery":true}`
	httpContinuityGoal   = `{"role":"user","content":"Summarize the lookup for task 472."}`
)

type continuityHTTPUpstream struct {
	service.HTTPUpstream
	mu     sync.Mutex
	bodies []string
	ids    []int64
	first  string
	reply  func(int) (*http.Response, error)
}

func (u *continuityHTTPUpstream) Do(req *http.Request, _ string, id int64, _ int) (*http.Response, error) {
	b, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	u.mu.Lock()
	u.bodies = append(u.bodies, string(b))
	u.ids = append(u.ids, id)
	n := len(u.ids)
	u.mu.Unlock()
	if u.reply != nil {
		return u.reply(n)
	}
	output := `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"continued"}]}`
	if n == 1 && u.first != "" {
		output = u.first
	}
	return continuityHTTPCompleted(n, output), nil
}
func continuityHTTPCompleted(n int, output string) *http.Response {
	body := fmt.Sprintf("data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_http_%d\",\"status\":\"completed\",\"model\":\"gpt-6.3-astra\",\"output\":[%s],\"usage\":{\"input_tokens\":5,\"output_tokens\":3}}}\n\n", n, output)
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body))}
}

func newHTTPContinuity(t *testing.T, client *redis.Client, upstream service.HTTPUpstream, policy string, accounts ...service.Account) (*OpenAIGatewayHandler, *service.SettingService) {
	t.Helper()
	settings := service.NewSettingService(&toggleSettingRepo{values: map[string]string{
		service.SettingKeyOpenAI409OmitEncryptedHistoryEnabled: "true", service.SettingKeyOpenAI400OmitEncryptedHistoryEnabled: "true",
		service.SettingKeyOpenAIWSContinuity: policy,
	}}, &config.Config{})
	if len(accounts) == 0 {
		accounts = issue715Accounts()[1:]
	}
	h := newOpenAIResponsesFailoverTestHandlerWithSettingsAndCache(t, upstream, repository.NewGatewayCache(client), settings, accounts...)
	return h, settings
}

func httpContinuityRequest(t *testing.T, h *OpenAIGatewayHandler, stream bool, input string, mutate ...func(*gin.Context)) *httptest.ResponseRecorder {
	t.Helper()
	data := fmt.Sprintf(`{"model":"gpt-6.3-astra","store":false,"stream":%t,"tools":[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{}}}],"input":[%s]}`, stream, input)
	c, rec := newIssue715Context(t, data)
	c.Request.Header.Set("session_id", "continuity-http")
	c.Request.Header.Set("thread-id", "continuity-thread")
	c.Request.Header.Set("user-agent", "codex_cli_rs/0.120.0")
	for _, f := range mutate {
		f(c)
	}
	h.Responses(c)
	return rec
}
func continuityLongLog() string {
	return "lookup marker 937 " + strings.Repeat("前", 1800) + "TEST_ORDER_742_FAILED" + strings.Repeat("后", 1800) + " done"
}

func TestOpenAIHTTPContinuityDelivered(t *testing.T) {
	clients := issue805Redis(t)
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprint(stream), func(t *testing.T) {
			client := clients()
			require.NoError(t, client.FlushDB(t.Context()).Err())
			u := &continuityHTTPUpstream{first: continuityCall}
			h, _ := newHTTPContinuity(t, client, u, httpContinuityPolicy)
			first := httpContinuityRequest(t, h, stream, continuityGoal)
			require.Equal(t, 200, first.Code, first.Body.String())
			require.Contains(t, first.Body.String(), "call_once")
			next, _ := newHTTPContinuity(t, clients(), u, httpContinuityPolicy)
			// A fresh result can be followed by a user message. Its middle is
			// still needed even when the HTTP producer has not changed.
			input := strings.Replace(continuityOutput, "lookup marker 937", continuityLongLog(), 1) + "," + httpContinuityGoal
			result := httpContinuityRequest(t, next, !stream, input)
			require.Equal(t, 200, result.Code, result.Body.String())
			require.Contains(t, result.Body.String(), "continued")
			require.Equal(t, []int64{2, 2}, u.ids)
			raw := u.bodies[1]
			require.Equal(t, 1, strings.Count(raw, continuityLongLog()))
			require.Equal(t, 1, strings.Count(raw, "lookup marker 937"))
			require.Contains(t, raw, "task 472")
			require.False(t, gjson.Get(raw, `input.#(type=="function_call")`).Exists())
			require.False(t, gjson.Get(raw, `input.#(type=="function_call_output")`).Exists())
			require.NotContains(t, raw, "previous_response_id")
			require.Equal(t, "assistant", gjson.Get(raw, "input.0.role").Str)
			require.NotContains(t, raw, "function_call_output")
			again := httpContinuityRequest(t, h, stream, input)
			require.Equal(t, 409, again.Code, again.Body.String())
			require.Contains(t, again.Body.String(), "tool_already_submitted")
			require.Len(t, u.bodies, 2)
		})
	}
}

func TestOpenAIHTTPContinuityNativeContext(t *testing.T) {
	clients := issue805Redis(t)
	for _, kind := range []string{"tool_call", "local_shell_call", "mcp_tool_call", "function_call", "item_reference"} {
		t.Run(kind, func(t *testing.T) {
			client := clients()
			require.NoError(t, client.FlushDB(t.Context()).Err())
			u := &continuityHTTPUpstream{}
			h, _ := newHTTPContinuity(t, client, u, httpContinuityPolicy)
			call := strings.Replace(continuityCall, "function_call", kind, 1)
			if kind == "item_reference" {
				call = `{"id":"call_once","type":"item_reference"}`
			}
			rec := httpContinuityRequest(t, h, true, continuityGoal+","+call+","+continuityOutput+","+httpContinuityGoal)
			require.Equal(t, 200, rec.Code, rec.Body.String())
			require.Len(t, u.bodies, 1)
			require.Equal(t, 1, strings.Count(u.bodies[0], "lookup marker 937"))
			require.NotContains(t, u.bodies[0], "Client-reported tool result")
			require.Empty(t, client.Keys(t.Context(), "openai_ws_repair:*").Val())
		})
	}
}

func TestOpenAIHTTPContinuityMismatch(t *testing.T) {
	client := issue805Redis(t)()
	u := &continuityHTTPUpstream{}
	h, _ := newHTTPContinuity(t, client, u, httpContinuityPolicy)
	input := continuityGoal + "," + continuityCall + "," + strings.ReplaceAll(continuityOutput, "call_once", "call_wrong") + "," + httpContinuityGoal
	result := httpContinuityRequest(t, h, false, input)
	require.Equal(t, 400, result.Code, result.Body.String())
	require.Contains(t, result.Body.String(), "call_id")
	require.Empty(t, u.bodies)
}

func TestOpenAIHTTPContinuityBatch(t *testing.T) {
	clients := issue805Redis(t)
	for _, name := range []string{"eight", "partial", "duplicate", "reversed", "custom", "wrong_kind", "wrong_id", "failed", "lost", "pending", "conflict", "redis_type", "copied", "media", "ambiguous", "encrypted", "no_goal", "generic_goal", "goal_before", "parts", "opaque_next"} {
		t.Run(name, func(t *testing.T) {
			client := clients()
			require.NoError(t, client.FlushDB(t.Context()).Err())
			calls, results := continuityBatch(8)
			if name == "custom" {
				calls = strings.ReplaceAll(strings.ReplaceAll(calls, `"function_call"`, `"custom_tool_call"`), `"arguments"`, `"input"`)
				results = strings.ReplaceAll(results, "function_call_output", "custom_tool_call_output")
			}
			u := &continuityHTTPUpstream{first: calls}
			h, _ := newHTTPContinuity(t, client, u, httpContinuityPolicy)
			first := httpContinuityRequest(t, h, true, continuityGoal)
			require.Equal(t, 200, first.Code, first.Body.String())
			keys, err := client.Keys(t.Context(), "openai_tool_provenance:*").Result()
			require.NoError(t, err)
			require.Len(t, keys, 8)
			raw, err := client.Get(t.Context(), keys[0]).Result()
			require.NoError(t, err)
			require.True(t, strings.HasPrefix(raw, "http:"), raw)
			for _, secret := range []string{"call_batch", "fixture-token", "continuity-thread", "9007199254740993", "project", "lookup", "task 472"} {
				require.NotContains(t, raw, secret)
			}
			goal := "," + httpContinuityGoal
			want := 400
			switch name {
			case "eight", "custom":
				want = 200
			case "parts":
				results = strings.ReplaceAll(results, `"lookup marker 937"`, `[{"type":"input_text","text":"lookup marker 937"}]`)
				want = 200
			case "opaque_next":
				u.reply = func(n int) (*http.Response, error) { return continuityHTTPCompleted(n, issue715Agent), nil }
				want = 200
			case "goal_before":
				results = httpContinuityGoal + "," + results
				goal = ""
				want = 200
			case "reversed":
				var out []string
				for _, item := range gjson.Parse("[" + results + "]").Array() {
					out = append([]string{item.Raw}, out...)
				}
				results = strings.Join(out, ",")
				want = 200
			case "partial":
				_, results = continuityBatch(7)
			case "duplicate":
				results = strings.Replace(results, "call_batch_1", "call_batch_0", 1)
			case "wrong_kind":
				results = strings.Replace(results, "function_call_output", "custom_tool_call_output", 1)
			case "wrong_id":
				results = strings.Replace(results, "call_batch_5", "call_batch_9", 1)
			case "no_goal":
				goal = ""
				want = 422
			case "generic_goal":
				goal = `,{"role":"user","content":"继续"}`
				want = 422
			case "media":
				results = strings.Replace(results, `"lookup marker 937"`, `[{"type":"input_image","image_url":"fixture"}]`, 1)
			case "ambiguous":
				results = strings.Replace(results, `"output":`, `"output":"other","output":`, 1)
			case "encrypted":
				results = strings.Replace(results, `"output":`, `"encrypted_content":"other","output":`, 1)
			case "failed", "pending", "conflict":
				require.NoError(t, client.Set(t.Context(), keys[0], name, time.Minute).Err())
			case "lost", "redis_type":
				require.NoError(t, client.Del(t.Context(), keys[0]).Err())
				if name == "redis_type" {
					require.NoError(t, client.LPush(t.Context(), keys[0], "invalid").Err())
					want = 409
				}
			case "copied":
				_, results = continuityBatch(7)
				// One existing grant cannot stand in for a subset of the original batch.
				for _, key := range keys {
					require.NoError(t, client.Set(t.Context(), key, raw, time.Minute).Err())
				}
			}
			next := httpContinuityRequest(t, h, false, results+goal)
			require.Equal(t, want, next.Code, next.Body.String())
			claims, err := client.Keys(t.Context(), "openai_ws_repair:*").Result()
			require.NoError(t, err)
			if want != 200 {
				require.Empty(t, claims)
				require.Len(t, u.bodies, 1)
				return
			}
			require.Len(t, claims, 8)
			require.Len(t, u.bodies, 2)
			require.Equal(t, 8, strings.Count(u.bodies[1], "lookup marker 937"))
			require.Contains(t, u.bodies[1], "task 472")
			for _, key := range claims {
				value, err := client.Get(t.Context(), key).Result()
				require.NoError(t, err)
				require.Len(t, value, 64)
				require.LessOrEqual(t, client.PTTL(t.Context(), key).Val(), service.OpenAIReadableShadowTTL)
			}
			if name == "opaque_next" {
				all, err := client.Keys(t.Context(), "*").Result()
				require.NoError(t, err)
				for _, key := range all {
					if client.Type(t.Context(), key).Val() == "string" {
						require.NotContains(t, client.Get(t.Context(), key).Val(), "lookup marker 937")
					}
				}
			}
		})
	}
}

// Identical session, thread and call IDs can belong to different people.
// An enabled switch applies to all of them without sharing receipts or claims.
func TestOpenAIHTTPContinuityGlobal(t *testing.T) {
	clients := issue805Redis(t)
	for _, id := range []struct{ group, key, user int64 }{
		{3132, 99, 100}, {3131, 99, 100}, {3131, 101, 102}, {3131, 103, 102},
	} {
		identity := func(c *gin.Context) {
			key := c.Keys[string(middleware.ContextKeyAPIKey)].(*service.APIKey)
			key.ID, key.UserID, key.User.ID = id.key, id.user, id.user
			*key.GroupID, key.Group.ID = id.group, id.group
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: id.user})
		}
		upstream := &continuityHTTPUpstream{first: continuityCall}
		first, _ := newHTTPContinuity(t, clients(), upstream, httpContinuityPolicy)
		second, _ := newHTTPContinuity(t, clients(), upstream, httpContinuityPolicy)
		require.Equal(t, 200, httpContinuityRequest(t, first, false, continuityGoal, identity).Code)
		result := httpContinuityRequest(t, second, true, continuityOutput+","+httpContinuityGoal, identity)
		require.Equal(t, 200, result.Code, result.Body.String())
		require.Contains(t, result.Body.String(), "continued")
		require.Equal(t, 409, httpContinuityRequest(t, first, false, continuityOutput+","+httpContinuityGoal, identity).Code)
		require.Len(t, upstream.bodies, 2)
	}
}

func TestOpenAIHTTPContinuityScope(t *testing.T) {
	clients := issue805Redis(t)
	for _, name := range []string{"disabled", "ws_only", "group", "key", "user", "session", "thread", "model", "other_client", "lite", "other_route", "mixed", "siwc", "excel", "token", "account", "store", "missing_session", "no_prior", "failed_write", "short_write", "cancel", "only_http"} {
		t.Run(name, func(t *testing.T) {
			client := clients()
			require.NoError(t, client.FlushDB(t.Context()).Err())
			u := &continuityHTTPUpstream{first: continuityCall}
			h, _ := newHTTPContinuity(t, client, u, httpContinuityPolicy)
			if name != "no_prior" {
				first := httpContinuityRequest(t, h, false, continuityGoal, func(c *gin.Context) {
					switch name {
					case "failed_write":
						c.Writer = &issue715DeliveryWriter{ResponseWriter: c.Writer, mode: "error"}
					case "short_write":
						c.Writer = &issue715DeliveryWriter{ResponseWriter: c.Writer, mode: "short"}
					case "cancel":
						ctx, cancel := context.WithCancel(c.Request.Context())
						t.Cleanup(cancel)
						c.Request = c.Request.WithContext(ctx)
						c.Writer = &issue715DeliveryWriter{ResponseWriter: c.Writer, mode: name, cancel: cancel}
					}
				})
				if name != "failed_write" && name != "short_write" {
					require.Equal(t, 200, first.Code, first.Body.String())
				}
			}
			start := len(u.bodies)
			accounts := issue715Accounts()[1:]
			policy := httpContinuityPolicy
			switch name {
			case "disabled":
				policy = "{}"
			case "ws_only":
				policy = strings.Replace(httpContinuityPolicy, "http_recovery", "turn_recovery", 1)
			case "mixed", "siwc", "excel":
				second := issue715Accounts()[0]
				switch name {
				case "mixed":
					second.Type = service.AccountTypeAPIKey
				case "siwc":
					second.Extra = map[string]any{service.OpenAISIWCEnabledKey: true}
				case "excel":
					second.Extra = map[string]any{"openai_excel_bps": true}
				}
				accounts = append(accounts, second)
			case "token":
				accounts[0].Credentials["access_token"] = "new-identity"
			case "account":
				accounts[0].ID = 3
			}
			next, _ := newHTTPContinuity(t, clients(), u, policy, accounts...)
			result := httpContinuityRequest(t, next, true, continuityOutput+","+httpContinuityGoal, func(c *gin.Context) {
				value, _ := c.Get(string(middleware.ContextKeyAPIKey))
				key := value.(*service.APIKey)
				switch name {
				case "user":
					key.User.ID = 101
					c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 101})
				case "group":
					*key.GroupID = 3131
					key.Group.ID = 3131
				case "key":
					key.ID = 100
				case "session":
					c.Request.Header.Set("session_id", "new")
				case "thread":
					c.Request.Header.Set("thread-id", "new")
				case "other_client":
					c.Request.Header.Set("user-agent", "http-test")
				case "model", "store":
					body, err := io.ReadAll(c.Request.Body)
					require.NoError(t, err)
					src := strings.Replace(string(body), "gpt-6.3-astra", "gpt-5.1", 1)
					if name == "store" {
						src = strings.Replace(string(body), `"store":false`, `"store":true`, 1)
					}
					c.Request.Body = io.NopCloser(strings.NewReader(src))
					c.Request.ContentLength = int64(len(src))
				case "missing_session":
					c.Request.Header.Del("session_id")
					c.Request.Header.Del("thread-id")
				case "lite":
					c.Request.Header.Set("X-OpenAI-Internal-Codex-Responses-Lite", "true")
				case "other_route":
					c.Request.URL.Path = "/openai/v1/responses"
				}
			})
			if name == "only_http" {
				require.Equal(t, 200, result.Code)
				require.Len(t, u.bodies, 2)
				return
			}
			require.GreaterOrEqual(t, result.Code, 400, result.Body.String())
			require.Len(t, u.bodies, start)
			require.Empty(t, client.Keys(t.Context(), "openai_ws_repair:*").Val())
		})
	}
}

func TestOpenAIHTTPContinuitySingleSend(t *testing.T) {
	clients := issue805Redis(t)
	for _, mode := range []string{"concurrent", "400", "429", "503", "transport", "stream_broken", "failed_event", "encrypted_400"} {
		t.Run(mode, func(t *testing.T) {
			client := clients()
			require.NoError(t, client.FlushDB(t.Context()).Err())
			u := &continuityHTTPUpstream{first: continuityCall}
			producer, _ := newHTTPContinuity(t, client, u, httpContinuityPolicy)
			require.Equal(t, 200, httpContinuityRequest(t, producer, true, continuityGoal).Code)
			first, _ := newHTTPContinuity(t, clients(), u, httpContinuityPolicy, issue715Accounts()...)
			second, _ := newHTTPContinuity(t, clients(), u, httpContinuityPolicy, issue715Accounts()...)
			input := continuityOutput + "," + httpContinuityGoal
			if mode == "concurrent" {
				start := make(chan struct{})
				codes := make(chan int, 2)
				for i, h := range []*OpenAIGatewayHandler{first, second} {
					go func() { <-start; codes <- httpContinuityRequest(t, h, i == 1, input).Code }()
				}
				close(start)
				require.ElementsMatch(t, []int{200, 409}, []int{<-codes, <-codes})
			} else {
				u.reply = func(n int) (*http.Response, error) {
					response := continuityHTTPCompleted(n, continuityAnswer)
					switch mode {
					case "transport":
						return nil, errors.New("fixture connection lost")
					case "failed_event":
						response.Body = io.NopCloser(strings.NewReader("data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"message\":\"fixture refusal\"}}}\n\n"))
					case "stream_broken":
						response.Body = io.NopCloser(strings.NewReader("data: {\"type\":\"response.output_text.delta\",\"delta\":\"part\"}\n\n"))
					default:
						response.Header.Set("Content-Type", "application/json")
						response.StatusCode = map[string]int{"400": 400, "429": 429, "503": 503, "encrypted_400": 400}[mode]
						data := `{"error":{"message":"fixture refusal"}}`
						if mode == "429" {
							data = `{"error":{"code":"insufficient_quota","type":"insufficient_quota","message":"You exceeded your current quota."}}`
						}
						if mode == "encrypted_400" {
							data = `{"error":{"code":"invalid_encrypted_content","message":"The encrypted content could not be verified."}}`
						}
						response.Body = io.NopCloser(strings.NewReader(data))
					}
					return response, nil
				}
				result := httpContinuityRequest(t, first, strings.Contains(mode, "stream") || mode == "failed_event", input)
				require.NotContains(t, result.Body.String(), "continued")
				replay := httpContinuityRequest(t, second, false, input)
				require.Equal(t, 409, replay.Code, replay.Body.String())
				require.Contains(t, replay.Body.String(), "tool_already_submitted")
			}
			require.Equal(t, []int64{2, 2}, u.ids)
		})
	}
}

type httpContinuityAudit struct {
	*recoveredWSAuditPrompt
	inspect func(context.Context, securityaudit.Request)
	block   bool
}

func (a *httpContinuityAudit) Evaluate(ctx context.Context, req securityaudit.Request) (*securityaudit.PromptDecision, error) {
	if strings.Contains(string(req.Body), "Client-reported tool result") || strings.Contains(string(req.Body), "Client-reported completed tool history") {
		a.inspect(ctx, req)
		if a.block {
			return &securityaudit.PromptDecision{Kind: securityaudit.DecisionBlock, ErrorCode: "prompt_guard_blocked"}, nil
		}
	}
	return &securityaudit.PromptDecision{Kind: securityaudit.DecisionAllow, AllowNextStage: true}, nil
}

func TestOpenAIHTTPContinuityRecheck(t *testing.T) {
	clients := issue805Redis(t)
	for _, mode := range []string{"audit", "switch", "proof", "usage"} {
		t.Run(mode, func(t *testing.T) {
			client := clients()
			require.NoError(t, client.FlushDB(t.Context()).Err())
			u := &continuityHTTPUpstream{first: continuityCall}
			h, settings := newHTTPContinuity(t, client, u, httpContinuityPolicy)
			require.Equal(t, 200, httpContinuityRequest(t, h, false, continuityGoal).Code)
			usage := &readable409UsageRepo{}
			next := newOpenAIResponsesFailoverTestHandlerWithUsage(t, u, repository.NewGatewayCache(clients()), settings, usage, issue715Accounts()[1])
			seen := 0
			audit := &httpContinuityAudit{recoveredWSAuditPrompt: &recoveredWSAuditPrompt{}, block: mode == "audit", inspect: func(ctx context.Context, req securityaudit.Request) {
				assert.True(t, req.NoBodyRetention && service.HasRecoveredContextPrivacy(ctx))
				seen++
				if mode == "switch" {
					assert.NoError(t, settings.SetOpenAIWSContinuity(ctx, service.OpenAIWSContinuitySettings{}))
				}
				if mode == "proof" {
					keys, err := client.Keys(ctx, "openai_tool_provenance:*").Result()
					assert.NoError(t, err)
					if !assert.Len(t, keys, 1) {
						return
					}
					assert.NoError(t, client.Set(ctx, keys[0], "conflict", time.Minute).Err())
				}
			}}
			next.contentModerationService = continuityModeration()
			next.securityAuditCoordinator = securityaudit.NewCoordinator(securityaudit.NewLegacyModerationAdapter(next.contentModerationService), audit)
			rec := httpContinuityRequest(t, next, true, continuityOutput+","+httpContinuityGoal)
			require.Positive(t, seen, rec.Body.String())
			if mode == "usage" {
				require.Equal(t, 200, rec.Code, rec.Body.String())
				require.Len(t, u.bodies, 2)
				require.Eventually(t, func() bool { return len(usage.snapshot()) == 1 }, time.Second, 10*time.Millisecond)
				row := usage.snapshot()[0]
				require.EqualValues(t, 5, row.InputTokens)
				require.EqualValues(t, 3, row.OutputTokens)
				require.EqualValues(t, 2, row.AccountID)
			} else {
				require.GreaterOrEqual(t, rec.Code, 400, rec.Body.String())
				require.Len(t, u.bodies, 1)
				require.Empty(t, client.Keys(t.Context(), "openai_ws_repair:*").Val())
				require.Empty(t, usage.snapshot())
			}
		})
	}
}

func httpContinuityExtra(t *testing.T, fields string) func(*gin.Context) {
	return func(c *gin.Context) {
		data, err := io.ReadAll(c.Request.Body)
		require.NoError(t, err)
		src := "{" + fields + "," + string(data[1:])
		c.Request.Body = io.NopCloser(strings.NewReader(src))
		c.Request.ContentLength = int64(len(src))
	}
}

func TestOpenAIHTTPContinuityPointer(t *testing.T) {
	clients := issue805Redis(t)
	for _, mode := range []string{"exact_json", "exact_sse", "no_goal", "other_known", "other_key", "expired", "revoked", "duplicate", "after_retry", "whole_history"} {
		t.Run(mode, func(t *testing.T) {
			client := clients()
			require.NoError(t, client.FlushDB(t.Context()).Err())
			u := &continuityHTTPUpstream{first: continuityCall}
			h, _ := newHTTPContinuity(t, client, u, httpContinuityPolicy)
			first := httpContinuityRequest(t, h, mode == "exact_sse", continuityGoal)
			require.Equal(t, 200, first.Code, first.Body.String())
			require.Contains(t, first.Body.String(), "resp_http_1")
			next, _ := newHTTPContinuity(t, clients(), u, httpContinuityPolicy)
			id := "resp_http_1"
			input := continuityOutput + "," + httpContinuityGoal
			switch mode {
			case "no_goal":
				input = continuityOutput
			case "whole_history":
				input = continuityGoal + "," + continuityCall + "," + input
			case "other_known":
				require.Equal(t, 200, httpContinuityRequest(t, h, false, httpContinuityGoal).Code)
				id = "resp_http_2"
			case "other_key":
				require.NoError(t, h.gatewayService.BindOpenAIHTTPResponseOwner(t.Context(), 3132, id, 100, 101))
			case "expired":
				id = "resp_missing"
			case "revoked":
				audit := &httpContinuityAudit{recoveredWSAuditPrompt: &recoveredWSAuditPrompt{}, inspect: func(ctx context.Context, req securityaudit.Request) {
					assert.NoError(t, h.gatewayService.BindOpenAIHTTPResponseOwner(ctx, 3132, id, 123, 101))
				}}
				next.contentModerationService = continuityModeration()
				next.securityAuditCoordinator = securityaudit.NewCoordinator(securityaudit.NewLegacyModerationAdapter(next.contentModerationService), audit)
			case "after_retry":
				require.Equal(t, 200, httpContinuityRequest(t, h, true, input).Code)
			}
			n := len(u.ids)
			rec := httpContinuityRequest(t, next, mode != "exact_sse", input, httpContinuityExtra(t, `"previous_response_id":"`+id+`"`))
			switch mode {
			case "exact_json", "exact_sse", "duplicate", "whole_history":
				require.Equal(t, 200, rec.Code, rec.Body.String())
				require.Len(t, u.ids, n+1)
				require.NotContains(t, u.bodies[n], "previous_response_id")
				require.Equal(t, 1, strings.Count(u.bodies[n], "lookup marker 937"))
				if mode == "duplicate" {
					replay := httpContinuityRequest(t, h, true, input)
					require.Equal(t, 409, replay.Code, replay.Body.String())
					require.Contains(t, replay.Body.String(), "tool_already_submitted")
					require.Len(t, u.ids, n+1)
				}
			case "after_retry":
				require.Equal(t, 409, rec.Code, rec.Body.String())
				require.Contains(t, rec.Body.String(), "tool_already_submitted")
				require.Len(t, u.ids, n)
			default:
				require.GreaterOrEqual(t, rec.Code, 400, rec.Body.String())
				if mode == "no_goal" {
					require.Contains(t, rec.Body.String(), "tool_goal_required")
				}
				require.Len(t, u.ids, n)
				require.Empty(t, client.Keys(t.Context(), "openai_ws_repair:*").Val())
			}
		})
	}
}

// A downstream client, two authenticated gateways, a real Redis and a
// loopback-only provider. The provider refuses any duplicate, invented call,
// lost result, wrong credential, retained pointer or rounded value.
func TestOpenAIHTTPContinuityLoopback(t *testing.T) {
	clients := issue805Redis(t)
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprint(stream), func(t *testing.T) {
			client := clients()
			require.NoError(t, client.FlushDB(t.Context()).Err())
			var attempts atomic.Int32
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := attempts.Add(1)
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				assert.Equal(t, "Bearer fixture-token-two", r.Header.Get("Authorization"))
				assert.Equal(t, "/backend-api/codex/responses", r.URL.Path)
				input := gjson.GetBytes(body, "input")
				output := continuityCall
				if n == 2 {
					if len(input.Array()) != 2 || input.Get("0.role").Str != "assistant" || strings.Count(input.Get("0.content").Str, "9007199254740993") != 1 ||
						input.Get("1.role").Str != "user" || !strings.Contains(input.Get("1.content").Str, "task 472") || gjson.GetBytes(body, "previous_response_id").Exists() ||
						gjson.GetBytes(body, "tools.0.name").Str != "lookup" {
						http.Error(w, "lossy or unsafe tool submission", 400)
						return
					}
					output = `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Task 472 has the recorded value 9007199254740993."}]}`
				} else if n != 1 {
					http.Error(w, "duplicate", 400)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				if n == 1 {
					_, _ = fmt.Fprintf(w, "event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":%s}\n\n", output)
					w.(http.Flusher).Flush()
				}
				_, _ = fmt.Fprintf(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_real_%d\",\"status\":\"completed\",\"model\":\"gpt-6.3-astra\",\"output\":[%s],\"usage\":{\"input_tokens\":5,\"output_tokens\":3}}}\n\ndata: [DONE]\n\n", n, output)
			}))
			defer provider.Close()
			target, err := url.Parse(provider.URL)
			require.NoError(t, err)
			usage := &readable409UsageRepo{}
			gateway := func() *httptest.Server {
				cfg := &config.Config{RunMode: config.RunModeSimple}
				cfg.Security.URLAllowlist.AllowInsecureHTTP = true
				upstream := &httpRebuildTransport{HTTPUpstream: testutil.NewRealHTTPUpstream(cfg), target: target}
				settings := service.NewSettingService(&contentModerationHandlerSettingRepo{values: map[string]string{service.SettingKeyOpenAI409OmitEncryptedHistoryEnabled: "true", service.SettingKeyOpenAIWSContinuity: httpContinuityPolicy}}, cfg)
				h := newOpenAIResponsesFailoverTestHandlerWithUsage(t, upstream, repository.NewGatewayCache(clients()), settings, usage, issue715Accounts()[1])
				template, _ := newIssue715Context(t, "{}")
				key := template.Keys[string(middleware.ContextKeyAPIKey)].(*service.APIKey)
				key.Key, key.Status, key.UserID = "fixture-http-key", service.StatusActive, key.User.ID
				key.User.Status = service.StatusActive
				key.Group.Status, key.Group.Hydrated = service.StatusActive, true
				h.apiKeyService = service.NewAPIKeyService(&wsRevalidationKeyRepoStub{current: key}, nil, nil, nil, nil, nil, cfg)
				router := gin.New()
				router.Use(gin.HandlerFunc(middleware.NewAPIKeyAuthMiddleware(h.apiKeyService, nil, cfg)))
				router.POST("/v1/responses", h.Responses)
				server := httptest.NewServer(router)
				t.Cleanup(server.Close)
				return server
			}
			first, second := gateway(), gateway()
			send := func(server *httptest.Server, token, input string, stream bool, prev string) (int, string) {
				text := fmt.Sprintf(`{"model":"gpt-6.3-astra","store":false,"stream":%t,%s"tools":[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{}}}],"input":[%s]}`, stream, prev, input)
				req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/v1/responses", strings.NewReader(text))
				require.NoError(t, err)
				req.Header.Set("Authorization", "Bearer "+token)
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("User-Agent", "codex_cli_rs/0.120.0")
				req.Header.Set("session_id", "loopback-session")
				req.Header.Set("thread-id", "loopback-thread")
				client := server.Client()
				client.Timeout = 8 * time.Second
				res, err := client.Do(req)
				require.NoError(t, err)
				defer res.Body.Close()
				b, err := io.ReadAll(res.Body)
				require.NoError(t, err)
				return res.StatusCode, string(b)
			}
			code, _ := send(first, "", continuityGoal, stream, "")
			require.Equal(t, 401, code)
			require.Zero(t, attempts.Load())
			code, answer := send(first, "fixture-http-key", continuityGoal, stream, "")
			require.Equal(t, 200, code, answer)
			require.Contains(t, answer, "call_once")
			next := strings.Replace(continuityOutput, "lookup marker 937", "9007199254740993", 1) + "," + httpContinuityGoal
			code, answer = send(second, "fixture-http-key", next, !stream, `"previous_response_id":"resp_real_1",`)
			require.Equal(t, 200, code, answer)
			require.Contains(t, answer, "Task 472 has the recorded value 9007199254740993.")
			code, answer = send(first, "fixture-http-key", next, stream, "")
			require.Equal(t, 409, code, answer)
			require.Contains(t, answer, "tool_already_submitted")
			require.EqualValues(t, 2, attempts.Load())
			require.Eventually(t, func() bool { return len(usage.snapshot()) == 2 }, time.Second, 10*time.Millisecond)
			for _, row := range usage.snapshot() {
				require.EqualValues(t, 5, row.InputTokens)
				require.EqualValues(t, 3, row.OutputTokens)
				require.EqualValues(t, 2, row.AccountID)
			}
		})
	}
}

// SSE clients may start their next request while another gateway is still
// committing the completed batch in Redis. Wait only for that exact token.
func TestOpenAIHTTPContinuityPending(t *testing.T) {
	clients := issue805Redis(t)
	for _, mode := range []string{"settled", "failed", "changed_token", "never_final"} {
		t.Run(mode, func(t *testing.T) {
			client := clients()
			require.NoError(t, client.FlushDB(t.Context()).Err())
			u := &continuityHTTPUpstream{first: strings.Replace(continuityCall, "lookup", "fixture-readable-B", 1)}
			h, _ := newHTTPContinuity(t, client, u, httpContinuityPolicy)
			var token string
			first := httpContinuityRequest(t, h, false, continuityGoal, func(c *gin.Context) {
				c.Writer = &readable409DeliveryWriter{ResponseWriter: c.Writer, observe: func() {
					keys, err := client.Keys(t.Context(), "openai_tool_provenance:*").Result()
					require.NoError(t, err)
					require.Len(t, keys, 1)
					token = client.Get(t.Context(), keys[0]).Val()
				}}
			})
			require.Equal(t, 200, first.Code)
			require.True(t, strings.HasPrefix(token, "pending:"))
			keys, err := client.Keys(t.Context(), "openai_tool_provenance:*").Result()
			require.NoError(t, err)
			require.Len(t, keys, 1)
			record, err := client.Get(t.Context(), keys[0]).Result()
			require.NoError(t, err)
			require.True(t, strings.HasPrefix(record, "http:"))
			if mode == "changed_token" {
				token = "pending:fixture:other"
			}
			require.NoError(t, client.Set(t.Context(), keys[0], token, time.Minute).Err())
			done := make(chan error, 1)
			go func() {
				time.Sleep(45 * time.Millisecond)
				switch mode {
				case "failed":
					record = "failed"
				case "never_final":
					done <- nil
					return
				}
				done <- client.Set(t.Context(), keys[0], record, time.Minute).Err()
			}()
			result := httpContinuityRequest(t, h, false, continuityOutput+","+httpContinuityGoal, func(c *gin.Context) {
				if mode == "never_final" {
					ctx, cancel := context.WithTimeout(c.Request.Context(), 160*time.Millisecond)
					t.Cleanup(cancel)
					c.Request = c.Request.WithContext(ctx)
				}
			})
			require.NoError(t, <-done)
			if mode == "settled" {
				require.Equal(t, 200, result.Code, result.Body.String())
				require.Len(t, u.bodies, 2)
				return
			}
			require.GreaterOrEqual(t, result.Code, 400, result.Body.String())
			require.Len(t, u.bodies, 1)
			require.Empty(t, client.Keys(t.Context(), "openai_ws_repair:*").Val())
		})
	}
}

func TestOpenAIHTTPContinuityBatchLimit(t *testing.T) {
	clients := issue805Redis(t)
	for _, size := range []int{63, 64, 65} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			c := clients()
			require.NoError(t, c.FlushDB(t.Context()).Err())
			calls, outputs := continuityBatch(size)
			u := &continuityHTTPUpstream{}
			u.reply = func(n int) (*http.Response, error) {
				if n != 1 {
					return continuityHTTPCompleted(n, continuityAnswer), nil
				}
				first := continuityHTTPCompleted(n, calls)
				var stream strings.Builder
				for index, item := range gjson.Parse("[" + calls + "]").Array() {
					fmt.Fprintf(&stream, "event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"output_index\":%d,\"item\":%s}\n\n", index, item.Raw)
				}
				first.Body = io.NopCloser(io.MultiReader(strings.NewReader(stream.String()), first.Body))
				return first, nil
			}
			h, _ := newHTTPContinuity(t, c, u, httpContinuityPolicy)
			first := httpContinuityRequest(t, h, true, continuityGoal)
			require.Equal(t, 200, first.Code)
			next := httpContinuityRequest(t, h, false, outputs+","+httpContinuityGoal)
			if size > 64 {
				require.Equal(t, 400, next.Code)
				require.Len(t, u.ids, 1)
				return
			}
			require.Equal(t, 200, next.Code, next.Body.String())
			require.Len(t, u.ids, 2)
			require.Equal(t, size, strings.Count(u.bodies[1], "lookup marker 937"))
		})
	}
}

// A missing goal must not consume a batch. The repaired request itself may
// deliver a new tool, which can be continued from another gateway over HTTP.
func TestOpenAIHTTPContinuityAfterGoal(t *testing.T) {
	clients := issue805Redis(t)
	for _, viaInstructions := range []bool{false, true} {
		t.Run(fmt.Sprint(viaInstructions), func(t *testing.T) {
			client := clients()
			require.NoError(t, client.FlushDB(t.Context()).Err())
			u := &continuityHTTPUpstream{reply: func(n int) (*http.Response, error) {
				output := continuityAnswer
				if n == 1 {
					output = continuityCall
				}
				if n == 2 {
					output = strings.Replace(continuityCall, "call_once", "call_again", 1)
				}
				return continuityHTTPCompleted(n, output), nil
			}}
			first, _ := newHTTPContinuity(t, client, u, httpContinuityPolicy)
			second, _ := newHTTPContinuity(t, clients(), u, httpContinuityPolicy)
			require.Equal(t, 200, httpContinuityRequest(t, first, false, continuityGoal).Code)
			fields := `"previous_response_id":"resp_http_1"`
			incomplete := httpContinuityRequest(t, second, true, continuityOutput, httpContinuityExtra(t, fields))
			require.Equal(t, 422, incomplete.Code, incomplete.Body.String())
			require.Contains(t, incomplete.Body.String(), "tool_goal_required")
			require.Empty(t, client.Keys(t.Context(), "openai_ws_repair:*").Val())
			input := continuityOutput + "," + httpContinuityGoal
			if viaInstructions {
				fields += `,"instructions":"Summarize the lookup for task 472."`
				input = continuityOutput
			}
			recovered := httpContinuityRequest(t, second, true, input, httpContinuityExtra(t, fields))
			require.Equal(t, 200, recovered.Code, recovered.Body.String())
			require.Contains(t, recovered.Body.String(), "call_again")
			secondResult := strings.NewReplacer("call_once", "call_again", "lookup marker 937", "lookup marker 938").Replace(continuityOutput)
			completed := httpContinuityRequest(t, first, false, secondResult+","+httpContinuityGoal, httpContinuityExtra(t, `"previous_response_id":"resp_http_2"`))
			require.Equal(t, 200, completed.Code, completed.Body.String())
			require.Equal(t, []int64{2, 2, 2}, u.ids)
			require.Contains(t, u.bodies[1], "task 472")
			require.Contains(t, u.bodies[2], "task 472")
			require.NotContains(t, u.bodies[2], "lookup marker 937")
			for _, marker := range []string{"lookup marker 937", "lookup marker 938"} {
				require.Equal(t, 1, strings.Count(strings.Join(u.bodies, ""), marker))
			}
		})
	}
}

func TestOpenAIHTTPContinuityNextBatch(t *testing.T) {
	clients := issue805Redis(t)
	calls, results := continuityBatch(2)
	u := &continuityHTTPUpstream{reply: func(n int) (*http.Response, error) {
		switch n {
		case 1:
			return continuityHTTPCompleted(n, continuityCall), nil
		case 2:
			return continuityHTTPCompleted(n, calls), nil
		}
		return continuityHTTPCompleted(n, continuityAnswer), nil
	}}
	h, _ := newHTTPContinuity(t, clients(), u, httpContinuityPolicy)
	next, _ := newHTTPContinuity(t, clients(), u, httpContinuityPolicy)
	require.Equal(t, 200, httpContinuityRequest(t, h, true, continuityGoal).Code)
	require.Equal(t, 200, httpContinuityRequest(t, h, false, httpContinuityGoal+","+continuityOutput).Code)
	prefix := httpContinuityGoal + "," + continuityCall + "," + continuityOutput + ","
	one, result := continuityBatch(1)
	inverted := strings.NewReplacer("batch_0", "batch_1", "batch_1", "batch_0").Replace(results)
	full := prefix + calls + "," + inverted
	for _, input := range []string{
		prefix + one + "," + result,
		prefix + strings.ReplaceAll(one+","+result, "call_batch_0", "call_extra") + "," + calls + "," + results,
		prefix + strings.ReplaceAll(calls, "lookup", "other") + "," + results,
		prefix + strings.ReplaceAll(calls+","+results, "batch_1", "unexpected"),
		prefix + calls + "," + result + "," + result,
		prefix + calls + "," + results + "," + result,
		httpContinuityGoal + "," + continuityOutput + "," + calls + "," + results,
	} {
		rec := httpContinuityRequest(t, next, true, input)
		require.GreaterOrEqual(t, rec.Code, 400, input)
	}
	require.Len(t, u.bodies, 2)
	start := make(chan struct{})
	responses := make(chan *httptest.ResponseRecorder, 2)
	for _, gateway := range []*OpenAIGatewayHandler{h, next} {
		go func() {
			<-start
			input := full
			if gateway == next {
				input = prefix + calls + "," + strings.ReplaceAll(inverted, "call_batch_", "fc_batch_")
			}
			responses <- httpContinuityRequest(t, gateway, true, input)
		}()
	}
	close(start)
	a, b := <-responses, <-responses
	require.ElementsMatch(t, []int{200, 409}, []int{a.Code, b.Code}, a.Body.String()+b.Body.String())
	require.Len(t, u.bodies, 3)
	require.Equal(t, 3, strings.Count(u.bodies[2], "lookup marker 937"))
	require.NotContains(t, u.bodies[2], "Client-reported tool result")
	require.NotContains(t, u.bodies[2], "fc_batch_")
	require.Equal(t, 409, httpContinuityRequest(t, next, false, full).Code)
	require.Equal(t, 409, httpContinuityRequest(t, h, false, httpContinuityGoal+","+results).Code)
	require.Len(t, u.bodies, 3)
}

func TestOpenAIHTTPContinuityHistoryAliases(t *testing.T) {
	clients := issue805Redis(t)
	for _, custom := range []bool{false, true} {
		client := clients()
		require.NoError(t, client.FlushDB(t.Context()).Err())
		call, result, alias := continuityCall, continuityOutput, "fc_once"
		if custom {
			call = strings.NewReplacer("function_call", "custom_tool_call", "arguments", "input").Replace(call)
			result, alias = strings.ReplaceAll(result, "function_call_output", "custom_tool_call_output"), "ctc_once"
		}
		aliasCall := strings.ReplaceAll(call, "call_once", alias)
		aliasResult := strings.ReplaceAll(result, "call_once", alias)
		u := &continuityHTTPUpstream{first: call}
		h, _ := newHTTPContinuity(t, client, u, httpContinuityPolicy)
		require.Equal(t, 200, httpContinuityRequest(t, h, true, continuityGoal).Code)
		require.Equal(t, 200, httpContinuityRequest(t, h, true, result+","+httpContinuityGoal).Code)
		for _, pair := range []string{call + "," + aliasResult, aliasCall + "," + result, aliasCall + "," + aliasResult, `{"type":"item_reference","id":"call_once"},` + result} {
			history := continuityGoal + "," + pair
			rec := httpContinuityRequest(t, h, true, history)
			require.Equal(t, 409, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), "tool_already_submitted")
			rec = httpContinuityRequest(t, h, true, history+","+continuityAnswer+","+httpContinuityGoal)
			require.Equal(t, 200, rec.Code, rec.Body.String())
			require.Equal(t, 1, strings.Count(u.bodies[len(u.bodies)-1], "lookup marker 937"), pair)
		}
		ambiguous := call + "," + aliasCall + "," + result + "," + httpContinuityGoal
		require.GreaterOrEqual(t, httpContinuityRequest(t, h, true, ambiguous).Code, 400)
		require.Len(t, u.bodies, 6)
	}
}
