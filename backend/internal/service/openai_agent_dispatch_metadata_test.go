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

const metaTestAttribute = `,"internal_chat_message_metadata_passthrough":{"fixture":true}`

func metadataTestBodies() ([]byte, []byte) {
	add := func(v string) string { return strings.TrimSuffix(v, "}") + metaTestAttribute + "}" }
	call := `{"type":"function_call","name":"read","call_id":"call_123","arguments":"{}","n":9007199254740993}`
	out := `{"type":"function_call_output","call_id":"call_123","output":[{"type":"input_text","text":"result","internal_chat_message_metadata_passthrough":"nested"}]}`
	return dispatchTestBody(dispatchTestGoal, add(dispatchTestOne), add(call), add(out), dispatchTestTwo), dispatchTestBody(dispatchTestGoal, dispatchTestOne, call, out, dispatchTestTwo)
}
func TestAgentDispatchMetadataStrict(t *testing.T) {
	src, canonical := metadataTestBodies()
	for _, tc := range []struct{ name, old, new string }{
		{"cipher", "synthetic-A", "different"}, {"sender", "parent", "different"}, {"recipient", "child", "another"}, {"plain", "synthetic-B", "other"},
		{"name", "read", "tool"}, {"args", "{}", "[]"}, {"callid", "call_123", "call_999"}, {"number", "9007199254740993", "9007199254740992"},
		{"output", "result", "fake-result"}, {"nested", "nested", "changed"}, {"value", "9007199254740993", "9007199254740993.0"},
		{"extra", `"name":"read"`, `"name":"read","fake":0`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := dispatchTestService()
			manager, c, account := issue715WSManager(t, svc, context.Background())
			defer manager.abort()
			c.Request.Method = http.MethodPost
			SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
			ctx := svc.WithOpenAIAgentMessageRecovery(context.Background(), c, src, "fixture", "gpt-6-astra")
			r := openAIAgentRecoveryFromContext(ctx)
			require.NotNil(t, r.dispatchMetadata)
			require.Len(t, r.keys, 2)
			require.True(t, r.dispatch.intact(src))
			require.False(t, r.dispatch.intact(canonical))
			before := *r
			require.NoError(t, before.selectDispatchMetadata(c, account, src))
			require.Zero(t, before.metadataAccountID)
			require.False(t, before.dispatch.intact(canonical))
			account.Type = AccountTypeOAuth
			attempt := *r
			require.NoError(t, attempt.selectDispatchMetadata(c, account, src))
			require.Equal(t, account.ID, attempt.metadataAccountID)
			require.True(t, attempt.dispatch.intact(canonical))
			require.False(t, attempt.dispatch.intact(src))
			require.Equal(t, openAIAgentRecoveryItemDigests(canonical), attempt.items)
			require.Equal(t, [][32]byte{r.keys[1]}, attempt.consumedDispatchKeys())
			require.Equal(t, [][32]byte{r.keys[0]}, r.consumedDispatchKeys())
			require.True(t, r.dispatch.intact(src))
			require.Zero(t, r.metadataAccountID)
			mutated := bytes.Replace(canonical, []byte(tc.old), []byte(tc.new), 1)
			require.NotEqual(t, canonical, mutated)
			require.False(t, attempt.dispatch.intact(mutated))
			tampered := *r
			require.Error(t, tampered.selectDispatchMetadata(c, account, mutated))
			attempt.oauthReplayPrepared = true
			attempt.httpProjection = &openAI409ProjectionDigest{}
			attempt.oauthInputDigest = openAIAgentRecoveryInputDigest(canonical)
			attempt.oauthControlsDigest = openAI409ControlsDigest(canonical)
			req, e := http.NewRequest(http.MethodPost, "https://upstream.invalid/v1/responses", bytes.NewReader(mutated))
			require.NoError(t, e)
			_, err := svc.prepareOpenAIAgentRecoveryAttempt(context.WithValue(ctx, openAIAgentRecoveryContextKey{}, &attempt), account, req)
			require.Error(t, err)
			require.Nil(t, attempt.delivery)
		})
	}
}
func TestAgentDispatchMetadataFences(t *testing.T) {
	src, canonical := metadataTestBodies()
	for _, version := range []string{"original", "canonical"} {
		for _, test := range []string{"failed", "conflict", "owner", "post_lookup_conflict", "post_lookup_missing"} {
			t.Run(version+"/"+test, func(t *testing.T) {
				svc := dispatchTestService()
				manager, c, account := issue715WSManager(t, svc, context.Background())
				defer manager.abort()
				c.Request.Method = http.MethodPost
				SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
				observe := func() *openAIAgentRecoveryRequest {
					return openAIAgentRecoveryFromContext(svc.WithOpenAIAgentMessageRecovery(context.Background(), c, src, "fixture", "gpt-6-astra"))
				}
				first := observe()
				require.Len(t, first.keys, 2)
				idx := 0
				if version == "canonical" {
					idx = 1
				}
				key := first.keys[idx]
				owner := openAIAgentRecoveryBinding{accountID: account.ID, expiresAt: time.Now().Add(time.Minute)}
				owner.failed = test == "failed"
				owner.conflicted = test == "conflict"
				svc.agentMessageRecovery.bindings = map[[32]byte]openAIAgentRecoveryBinding{key: owner}
				r := observe()
				switch test {
				case "conflict", "failed":
					require.True(t, r.conflict || r.lookupErr != nil)
				default:
					require.NotNil(t, r.owner)
					require.Equal(t, account.ID, r.owner.accountID)
					require.Error(t, svc.checkOpenAIAgentRecoveryRecords(context.Background(), r, openAIAgentRecoveryBinding{accountID: account.ID + 1}))
					if test == "post_lookup_missing" {
						delete(svc.agentMessageRecovery.bindings, key)
					}
					if test == "post_lookup_conflict" {
						v := owner
						v.conflicted = true
						svc.agentMessageRecovery.bindings[key] = v
					}
					err := svc.checkOpenAIAgentRecoveryRecords(context.Background(), r, owner)
					if test == "owner" {
						require.NoError(t, err)
					} else {
						require.Error(t, err)
					}
				}
			})
		}
	}
	t.Run("http_and_metadata_only", func(t *testing.T) {
		svc := dispatchTestService()
		manager, c, _ := issue715WSManager(t, svc, context.Background())
		defer manager.abort()
		r := &openAIAgentRecoveryRequest{dispatch: svc.agentDispatch(src, 715), items: openAIAgentRecoveryItemDigests(src)}
		c.Request.Method = http.MethodPost
		SetOpenAIClientTransport(c, OpenAIClientTransportWS)
		require.Nil(t, r.freezeDispatchMetadata(c, src))
		SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
		require.NotNil(t, r.freezeDispatchMetadata(c, src))
		require.Nil(t, r.freezeDispatchMetadata(c, canonical))
		r.previousResponseID = "fixture"
		require.Nil(t, r.freezeDispatchMetadata(c, src))
		r.previousResponseID = ""
		r.disallowLearning = true
		require.Nil(t, r.freezeDispatchMetadata(c, src))
		r.disallowLearning = false
		r.dispatch.enforce = false
		require.Nil(t, r.freezeDispatchMetadata(c, src))
	})
}
