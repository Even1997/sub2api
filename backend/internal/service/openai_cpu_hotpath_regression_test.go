//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type stub409SettingRepo struct {
	SettingRepository
	mu         sync.Mutex
	values     map[string]string
	getErr     error
	getAllErr  error
	getCalls   atomic.Int64
	blockGetCh chan struct{}
	inGetCh    chan struct{}
}

func (r *stub409SettingRepo) GetValue(ctx context.Context, key string) (string, error) {
	r.getCalls.Add(1)
	if r.inGetCh != nil {
		select {
		case r.inGetCh <- struct{}{}:
		default:
		}
	}
	if r.blockGetCh != nil {
		select {
		case <-r.blockGetCh:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.getErr != nil {
		return "", r.getErr
	}
	v, ok := r.values[key]
	if !ok {
		return "", ErrSettingNotFound
	}
	return v, nil
}

func (r *stub409SettingRepo) GetAll(ctx context.Context) (map[string]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.getAllErr != nil {
		return nil, r.getAllErr
	}
	out := make(map[string]string, len(r.values))
	for k, v := range r.values {
		out[k] = v
	}
	return out, nil
}

func TestOpenAI409OmitHistoryCached_HitNotFoundErrorAndCancel(t *testing.T) {
	// 1. Cache hit coalesces DB reads.
	repo := &stub409SettingRepo{
		values: map[string]string{SettingKeyOpenAI409OmitEncryptedHistoryEnabled: "true"},
	}
	svc := NewSettingService(repo, nil)
	require.True(t, svc.IsOpenAI409OmitEncryptedHistoryEnabledCached(context.Background()))
	require.True(t, svc.IsOpenAI409OmitEncryptedHistoryEnabledCached(context.Background()))
	require.Equal(t, int64(1), repo.getCalls.Load())

	// 2. ErrSettingNotFound is negatively cached as false.
	missingRepo := &stub409SettingRepo{values: map[string]string{}}
	missingSvc := NewSettingService(missingRepo, nil)
	require.False(t, missingSvc.IsOpenAI409OmitEncryptedHistoryEnabledCached(context.Background()))
	require.False(t, missingSvc.IsOpenAI409OmitEncryptedHistoryEnabledCached(context.Background()))
	require.Equal(t, int64(1), missingRepo.getCalls.Load())

	// 3. Transient DB error fails closed and is NOT cached.
	flakyRepo := &stub409SettingRepo{
		values: map[string]string{SettingKeyOpenAI409OmitEncryptedHistoryEnabled: "true"},
		getErr: errors.New("transient db timeout"),
	}
	flakySvc := NewSettingService(flakyRepo, nil)
	require.False(t, flakySvc.IsOpenAI409OmitEncryptedHistoryEnabledCached(context.Background()))
	flakyRepo.mu.Lock()
	flakyRepo.getErr = nil
	flakyRepo.mu.Unlock()
	require.True(t, flakySvc.IsOpenAI409OmitEncryptedHistoryEnabledCached(context.Background()))
	require.Equal(t, int64(2), flakyRepo.getCalls.Load())

	// 4. Caller context cancellation returns promptly while DB read is blocked.
	slowRepo := &stub409SettingRepo{
		values:     map[string]string{SettingKeyOpenAI409OmitEncryptedHistoryEnabled: "true"},
		blockGetCh: make(chan struct{}),
		inGetCh:    make(chan struct{}, 1),
	}
	slowSvc := NewSettingService(slowRepo, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	start := time.Now()
	require.False(t, slowSvc.IsOpenAI409OmitEncryptedHistoryEnabledCached(ctx))
	require.Less(t, time.Since(start), 500*time.Millisecond, "canceled caller must not block for full 2s DB timeout")
	close(slowRepo.blockGetCh)
}

func TestOpenAI409OmitHistoryCached_GenerationPreventsStaleOverwrite(t *testing.T) {
	repo := &stub409SettingRepo{
		values:     map[string]string{SettingKeyOpenAI409OmitEncryptedHistoryEnabled: "true"},
		blockGetCh: make(chan struct{}),
		inGetCh:    make(chan struct{}, 1),
	}
	svc := NewSettingService(repo, nil)

	// Start a reader that will observe stale "true" from DB.
	readDone := make(chan bool, 1)
	go func() {
		readDone <- svc.IsOpenAI409OmitEncryptedHistoryEnabledCached(context.Background())
	}()

	// Wait until the reader is inside GetValue, then simulate UpdateSettings
	// turning the feature OFF before GetValue finishes.
	<-repo.inGetCh
	repo.mu.Lock()
	repo.values[SettingKeyOpenAI409OmitEncryptedHistoryEnabled] = "false"
	repo.mu.Unlock()
	svc.storeOpenAI409OmitHistoryCache(false)

	// Unblock the stale DB read.
	close(repo.blockGetCh)
	require.False(t, <-readDone, "superseded reader must observe the newer stored value")

	// Subsequent hot-path reads must remain false (not overwritten with stale true).
	require.False(t, svc.IsOpenAI409OmitEncryptedHistoryEnabledCached(context.Background()))
	require.Equal(t, int64(1), repo.getCalls.Load())

	// Partial refresh failure must invalidate cache instead of keeping stale true.
	svc.storeOpenAI409OmitHistoryCache(true)
	require.True(t, svc.IsOpenAI409OmitEncryptedHistoryEnabledCached(context.Background()))
	repo.mu.Lock()
	repo.getAllErr = errors.New("partial reload db error")
	repo.mu.Unlock()
	svc.refreshCachedSettingsAfterWrite(context.Background(), &SystemSettings{}, OmittedSettingKeys{SettingKeyOpenAI409OmitEncryptedHistoryEnabled: {}})
	// Cache is now expired, so next call hits DB and sees persisted "false".
	require.False(t, svc.IsOpenAI409OmitEncryptedHistoryEnabledCached(context.Background()))
	require.Equal(t, int64(2), repo.getCalls.Load())
}

func TestOpenAIReadableShadowFastEligible_EscapedAndPrettyPrintedNotFalseRejected(t *testing.T) {
	// 1. Python json.dumps(ensure_ascii=True) CJK string input:
	// 13,000 × `\u4e2d` = 78,000 wire bytes (>64 KB), decodes to 39,000 UTF-8 bytes (<=64 KB).
	cjkEscaped := strings.Repeat(`\u4e2d`, 13000)
	wireEscapedStringInput := []byte(`{"model":"gpt-5.4","input":"` + cjkEscaped + `"}`)
	require.Greater(t, len(wireEscapedStringInput), OpenAIReadableShadowMaxBytes)
	require.True(t, openAIReadableShadowFastEligible(wireEscapedStringInput), "escaped CJK string input compacting under 64 KB must not be false-rejected")
	strCandidate := openAIReadableShadowCandidate(wireEscapedStringInput)
	require.NotNil(t, strCandidate)
	require.LessOrEqual(t, len(strCandidate.Input), OpenAIReadableShadowMaxBytes)

	// 2. Python json.dumps(ensure_ascii=True) CJK array input + retained agent_message
	// (omission re-marshals source, decoding \u4e2d to 3-byte UTF-8).
	wireEscapedBody := []byte(`{"model":"gpt-5.4","input":[{"type":"message","role":"user","content":"` + cjkEscaped + `"},{"type":"agent_message","encrypted_content":"opaque","summary":"note"}]}`)
	require.Greater(t, len(wireEscapedBody), OpenAIReadableShadowMaxBytes)
	require.True(t, openAIReadableShadowFastEligible(wireEscapedBody), "escaped CJK array payload compacting under 64 KB must not be false-rejected")
	candidate := openAIReadableShadowCandidate(wireEscapedBody)
	require.NotNil(t, candidate)
	require.LessOrEqual(t, len(candidate.Input), OpenAIReadableShadowMaxBytes)

	// 3. Escaped instructions compacting under 64 KB when omission re-marshals source.
	wireEscapedInstr := []byte(`{"model":"gpt-5.4","instructions":"` + cjkEscaped + `","input":[{"type":"message","role":"user","content":"hi"},{"type":"agent_message","encrypted_content":"opaque","summary":"note"}]}`)
	require.Greater(t, len(wireEscapedInstr), OpenAIReadableShadowMaxBytes)
	require.True(t, openAIReadableShadowFastEligible(wireEscapedInstr))
	require.NotNil(t, openAIReadableShadowCandidate(wireEscapedInstr))

	// 4. Pretty-printed JSON array >64 KB on wire that compacts to <64 KB.
	var sb strings.Builder
	sb.WriteString(`{"model":"gpt-5.4","input":[{"type":"message","role":"user","content":[`)
	for i := 0; i < 600; i++ {
		if i > 0 {
			sb.WriteString(",\n")
		}
		sb.WriteString(strings.Repeat(" ", 80) + `{"type": "input_text", "text": "ok"}`)
	}
	sb.WriteString(`]},{"type":"agent_message","encrypted_content":"opaque","summary":"note"}]}`)
	prettyBody := []byte(sb.String())
	require.Greater(t, len(prettyBody), OpenAIReadableShadowMaxBytes)
	require.True(t, openAIReadableShadowFastEligible(prettyBody), "pretty-printed content array compacting under 64 KB must not be false-rejected")
	prettyCandidate := openAIReadableShadowCandidate(prettyBody)
	require.NotNil(t, prettyCandidate)
	require.LessOrEqual(t, len(prettyCandidate.Input), OpenAIReadableShadowMaxBytes)

	// 5. Plain >64 KB unescaped string (even with \n and \") is still rejected immediately.
	plainOverLimit := []byte(`{"model":"gpt-5.4","input":[{"type":"message","role":"user","content":"` + strings.Repeat("a\\n", 24000) + `"}]}`)
	require.False(t, openAIReadableShadowFastEligible(plainOverLimit))
	require.Nil(t, openAIReadableShadowCandidate(plainOverLimit))

	// 6. Truly huge escaped payload (>450 KB wire -> >75 KB strict lower bound) is still rejected early.
	hugeEscaped := []byte(`{"model":"gpt-5.4","input":[{"type":"message","role":"user","content":"` + strings.Repeat(`\u4e2d`, 80000) + `"}]}`)
	require.False(t, openAIReadableShadowFastEligible(hugeEscaped))
}

func TestObserveOpenAIAgentRecoveryOutputWithState_DeltaFastExitAndRevalidation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

	recoveryReq := &openAIAgentRecoveryRequest{
		keyID:           1,
		userID:          1,
		shadowModel:     "gpt-5.4",
		shadowEligible:  true,
		shadowCandidate: &openAIReadableShadow{Version: 2, Input: json.RawMessage(`[{"role":"user","content":"hi"}]`)},
	}
	recoveryReq.delivery = &openAIAgentRecoveryDelivery{request: recoveryReq}
	c.Request = req.WithContext(context.WithValue(req.Context(), openAIAgentRecoveryContextKey{}, recoveryReq))

	// 1. Delta frame with neither "response" nor "item" fast-exits as no-op.
	delta := []byte(`{"type":"response.output_text.delta","delta":"hello world"}`)
	require.NoError(t, observeOpenAIAgentRecoveryOutputWithState(c, delta, true, openAIUnambiguousUnknown))
	require.False(t, recoveryReq.shadowOutputSafe)
	require.False(t, recoveryReq.shadowUnsafeOutput)

	// 2. Known-invalid state skips observation entirely.
	completedValid := []byte(`{"type":"response.completed","response":{"status":"completed","error":null,"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}]}}`)
	require.NoError(t, observeOpenAIAgentRecoveryOutputWithState(c, completedValid, true, openAIUnambiguousInvalid))
	require.False(t, recoveryReq.shadowOutputSafe)

	// 3. Reset-to-unknown state re-validates and rejects duplicate keys.
	completedDupKeys := []byte(`{"type":"response.completed","response":{"status":"completed","error":null,"output":[]},"response":{"status":"failed"}}`)
	require.NoError(t, observeOpenAIAgentRecoveryOutputWithState(c, completedDupKeys, true, openAIUnambiguousUnknown))
	require.False(t, recoveryReq.shadowOutputSafe)

	// 4. Valid pre-validated terminal frame marks shadowOutputSafe.
	require.NoError(t, observeOpenAIAgentRecoveryOutputWithState(c, completedValid, true, openAIUnambiguousValid))
	require.True(t, recoveryReq.shadowOutputSafe)
}

func TestInspectOpenAIWSCompletedTools_NonStringCallIDMatchesFallback(t *testing.T) {
	body := []byte(`{"input":[{"type":"function_call","call_id":123},{"type":"function_call_output","call_id":123,"output":"ok"}]}`)
	fastCounts, fastDetail := inspectOpenAIWSCompletedTools(body)
	fallbackCounts, fallbackDetail := inspectOpenAIWSCompletedToolsFallback(body)
	require.Equal(t, fallbackCounts, fastCounts)
	require.Equal(t, fallbackDetail, fastDetail)
	require.Equal(t, "tool_invalid", fastDetail)
}

func TestOpenAIResponsesToolSchemasForPlatform_CombinedSinglePass(t *testing.T) {
	body := []byte(`{"model":"gpt-5.4","tools":[{"type":"function","name":"union_with_pattern","parameters":{"pattern":"(?=lookahead)","oneOf":[{"type":"object","properties":{"a":{"type":"string"}}}]}},{"type":"function","name":"null_root","parameters":{"type":null,"properties":{"x":{"type":"string","pattern":"(?<=behind)"}}}}]}`)
	sanitized, changed, err := sanitizeOpenAIResponsesToolSchemasForPlatform(body, PlatformOpenAI)
	require.NoError(t, err)
	require.True(t, changed)
	require.True(t, json.Valid(sanitized))

	var parsed map[string]any
	require.NoError(t, json.Unmarshal(sanitized, &parsed))
	tools := parsed["tools"].([]any)
	firstParams := tools[0].(map[string]any)["parameters"].(map[string]any)
	require.Equal(t, "object", firstParams["type"])
	require.NotContains(t, firstParams, "pattern")

	secondParams := tools[1].(map[string]any)["parameters"].(map[string]any)
	require.Equal(t, "object", secondParams["type"])
	xProp := secondParams["properties"].(map[string]any)["x"].(map[string]any)
	require.NotContains(t, xProp, "pattern")
}

func TestWave2CPUHotpathEquivalence(t *testing.T) {
	// 1. Empty base64 detection: real PNG data URI skips full walk; empty & escaped still caught.
	realImg := []byte(`{"input":[{"type":"message","role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,iVBORw0KGgoAAAANSUhEUg=="}]}]}`)
	require.False(t, openAIRequestBodyMayContainEmptyBase64InputImage(realImg))

	emptyImg := []byte(`{"input":[{"type":"message","role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,   "}]}]}`)
	require.True(t, openAIRequestBodyMayContainEmptyBase64InputImage(emptyImg))

	escapedCommaEmptyImg := []byte(`{"input":[{"type":"message","role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64\u002c"}]}]}`)
	require.True(t, openAIRequestBodyMayContainEmptyBase64InputImage(escapedCommaEmptyImg))

	// 2. Compaction trigger detection & ordering fast path with decoy text.
	decoyCompaction := []byte(`{"model":"gpt-5.4","input":[{"type":"message","role":"user","content":"mentions compaction_trigger and \u0061"}]}`)
	require.False(t, HasCompactionTriggerInInput(decoyCompaction))
	out, changed, err := NormalizeCompactionTriggerInputOrder(decoyCompaction)
	require.NoError(t, err)
	require.False(t, changed)
	require.Equal(t, decoyCompaction, out)

	misplacedTrigger := []byte(`{"model":"gpt-5.4","input":[{"type":"compaction_trigger"},{"type":"message","role":"user","content":"hi"}]}`)
	require.True(t, HasCompactionTriggerInInput(misplacedTrigger))
	out, changed, err = NormalizeCompactionTriggerInputOrder(misplacedTrigger)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, "compaction_trigger", gjson.GetBytes(out, "input.1.type").String())

	// 3. Responses Lite fast path without namespace tools patches reasoning + parallel_tool_calls.
	liteBody := []byte(`{"model":"gpt-5.4","tools":[{"type":"function","name":"echo"}],"input":[{"type":"message","role":"user","content":"hi"}]}`)
	liteOut, liteChanged, liteErr := normalizeOpenAIResponsesLiteToolsPayload(liteBody)
	require.NoError(t, liteErr)
	require.True(t, liteChanged)
	require.Equal(t, "all_turns", gjson.GetBytes(liteOut, "reasoning.context").String())
	require.Equal(t, gjson.False, gjson.GetBytes(liteOut, "parallel_tool_calls").Type)
	// Second pass is a zero-change no-op.
	liteOut2, liteChanged2, liteErr2 := normalizeOpenAIResponsesLiteToolsPayload(liteOut)
	require.NoError(t, liteErr2)
	require.False(t, liteChanged2)
	require.Equal(t, liteOut, liteOut2)

	// 4. Replay metadata fast path skips unmarshal when no reasoning item needs change.
	cleanReplay := []byte(`{"model":"gpt-5.4","store":false,"input":[{"type":"reasoning","encrypted_content":"abc","summary":[]},{"type":"message","role":"user","content":"hi"}]}`)
	replayOut, replayErr := normalizeOpenAIReplayMetadata(cleanReplay)
	require.NoError(t, replayErr)
	require.Equal(t, cleanReplay, replayOut)

	dirtyReplay := []byte(`{"model":"gpt-5.4","store":false,"input":[{"type":"reasoning","id":"rs_1","status":"completed","encrypted_content":"abc"}]}`)
	dirtyOut, dirtyErr := normalizeOpenAIReplayMetadata(dirtyReplay)
	require.NoError(t, dirtyErr)
	require.False(t, gjson.GetBytes(dirtyOut, "input.0.status").Exists())
	require.False(t, gjson.GetBytes(dirtyOut, "input.0.id").Exists())
	require.True(t, gjson.GetBytes(dirtyOut, "input.0.summary").IsArray())

	// 5. inputContainsText zero-alloc walk matches raw marker including angle brackets.
	require.True(t, inputContainsText([]any{map[string]any{"content": []any{map[string]any{"text": openAICompatClaudeCodeTodoGuardMarker}}}}, openAICompatClaudeCodeTodoGuardMarker))
	require.False(t, inputContainsText([]any{map[string]any{"content": "ordinary prompt"}}, openAICompatClaudeCodeTodoGuardMarker))

	// 6. Client metadata single-pass extraction matches envelope semantics.
	envelope := []byte(`{"type":"response.create","client_metadata":{"thread_id":"t-1"},"response":{"client_metadata":{"session_id":"s-1"}}}`)
	threadID, sessionID := extractOpenAIClientMetadataIdentitiesFast(envelope)
	require.Equal(t, OpenAIClientSessionIdentityResolved, threadID.status)
	require.Equal(t, "t-1", threadID.value)
	require.Equal(t, OpenAIClientSessionIdentityResolved, sessionID.status)
	require.Equal(t, "s-1", sessionID.value)
}
