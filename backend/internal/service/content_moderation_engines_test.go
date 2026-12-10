package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/typesafe"
	"github.com/stretchr/testify/require"
)

type typeSafeURLRoundTripper func(*http.Request) (*http.Response, error)

func (f typeSafeURLRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestContentModerationTypeSafeURLDefaults(t *testing.T) {
	for _, raw := range []string{
		`{}`, `{"engine":"typesafe"}`, `{"engine":"typesafe","typesafe":{}}`,
		`{"engine":"typesafe","typesafe":{"base_url":"  "}}`,
	} {
		t.Run(raw, func(t *testing.T) {
			repo := &contentModerationTestSettingRepo{values: map[string]string{SettingKeyContentModerationConfig: raw}}
			s := &ContentModerationService{settingRepo: repo}
			view, err := s.GetConfig(context.Background())
			require.NoError(t, err)
			require.Equal(t, typesafe.DefaultBaseURL, view.EngineConfigs["typesafe"].BaseURL)
			require.Equal(t, typesafe.JevLatestModel, view.EngineConfigs["typesafe"].Model)
			engine, blank := "typesafe", ""
			view, err = s.UpdateConfig(context.Background(), UpdateContentModerationConfigInput{Engine: &engine, BaseURL: &blank})
			require.NoError(t, err)
			require.Equal(t, typesafe.DefaultBaseURL, view.BaseURL)
		})
	}
}

func TestContentModerationTypeSafeURLSaveReloadAndRuntime(t *testing.T) {
	ctx := context.Background()
	cfg := defaultContentModerationConfig()
	cfg.Engine = "typesafe"
	cfg.TypeSafe = moderationEngineDefaults("typesafe")
	cfg.TypeSafe.APIKeys = []string{"fixture-key"}
	raw, err := json.Marshal(cfg)
	require.NoError(t, err)
	repo := &contentModerationRuntimeSettingRepo{values: map[string]string{
		SettingKeyRiskControlEnabled: "true", SettingKeyContentModerationConfig: string(raw),
	}}
	s := runtimeCacheTestService(repo, time.Hour)
	old, err := s.loadRuntimeSnapshot(ctx)
	require.NoError(t, err)
	s.markAPIKeyError("fixture-key", "typesafe API status 401", 10, 401, "typesafe")
	before := s.apiKeyStatuses([]string{"fixture-key"}, "typesafe")[0]
	for _, base := range []string{"https://first.example/relay/v1/", "https://second.example/other/v1/systemone/"} {
		view, err := s.UpdateConfig(ctx, UpdateContentModerationConfigInput{EngineConfigs: map[string]UpdateContentModerationEngineInput{"typesafe": {BaseURL: &base}}})
		require.NoError(t, err)
		require.Equal(t, strings.TrimRight(base, "/"), view.BaseURL)
		// A new service reads only the persisted setting, without the old cache.
		reloaded := &ContentModerationService{settingRepo: repo}
		view, err = reloaded.GetConfig(ctx)
		require.NoError(t, err)
		require.Equal(t, strings.TrimRight(base, "/"), view.EngineConfigs["typesafe"].BaseURL)
		snapshot, err := s.loadRuntimeSnapshot(ctx)
		require.NoError(t, err)
		require.Equal(t, view.BaseURL, snapshot.config.BaseURL)
		require.Equal(t, []string{"fixture-key"}, snapshot.config.apiKeys())
		expected := strings.TrimSuffix(strings.TrimRight(base, "/"), "/systemone")
		expected = strings.TrimSuffix(expected, "/v1") + typesafe.SystemOnePath
		calls := 0
		s.httpClient = &http.Client{Transport: typeSafeURLRoundTripper(func(req *http.Request) (*http.Response, error) {
			calls++
			require.Equal(t, expected, req.URL.String())
			return &http.Response{StatusCode: 401, Body: io.NopCloser(strings.NewReader(`{"detail":"fixture rejection"}`)), Header: make(http.Header)}, nil
		})}
		status := 0
		result, err := s.callModerationOnceWithInput(ctx, snapshot.config, "fixture-key", "fixture text", &status)
		require.ErrorContains(t, err, "status 401")
		require.Nil(t, result)
		require.Equal(t, 401, status)
		require.Equal(t, 1, calls)
		require.Equal(t, before, s.apiKeyStatuses([]string{"fixture-key"}, "typesafe")[0])
	}
	require.Equal(t, typesafe.DefaultBaseURL, old.config.BaseURL)
}

func TestContentModerationTypeSafeURLRejectsUnsafeSyntaxOnSave(t *testing.T) {
	for _, base := range []string{"/v1", "ftp://relay.example", "https://user:fixture@relay.example", "https://relay.example?token=fixture", "https://relay.example#fragment"} {
		t.Run(base, func(t *testing.T) {
			repo := &contentModerationTestSettingRepo{values: map[string]string{SettingKeyContentModerationConfig: `{}`}}
			s := &ContentModerationService{settingRepo: repo}
			_, err := s.UpdateConfig(context.Background(), UpdateContentModerationConfigInput{EngineConfigs: map[string]UpdateContentModerationEngineInput{"typesafe": {BaseURL: &base}}})
			require.Error(t, err)
			require.Equal(t, `{}`, repo.values[SettingKeyContentModerationConfig])
		})
	}
}

func TestContentModerationTypeSafeURL401StillFreezes(t *testing.T) {
	cfg := defaultContentModerationConfig()
	cfg.Engine = "typesafe"
	cfg.BaseURL = "https://relay.example/relay/v1/"
	cfg.APIKeys = []string{"fixture-key"}
	cfg.RetryCount = 0
	calls := 0
	s := &ContentModerationService{httpClient: &http.Client{Transport: typeSafeURLRoundTripper(func(req *http.Request) (*http.Response, error) {
		calls++
		require.Equal(t, "https://relay.example/relay/v1/systemone", req.URL.String())
		return &http.Response{StatusCode: 401, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"detail":"fixture rejection"}`))}, nil
	})}}
	result, err := s.callModeration(context.Background(), cfg, "fixture text")
	require.Error(t, err)
	require.Nil(t, result)
	require.Equal(t, 1, calls)
	status := s.apiKeyStatuses(cfg.APIKeys, "typesafe")[0]
	require.Equal(t, "frozen", status.Status)
	require.Equal(t, 401, status.LastHTTPStatus)
	require.Zero(t, status.SuccessCount)
	require.NotNil(t, status.FrozenUntil)
	require.InDelta(t, float64(10*time.Minute), float64(time.Until(*status.FrozenUntil)), float64(5*time.Second))
}

func TestContentModerationTypeSafeURLDoesNotRevalidateOtherProfile(t *testing.T) {
	cfg := defaultContentModerationConfig()
	// Preserve the other engine's existing URL policy when selecting TypeSafe.
	cfg.BaseURL = "https://openai.example?fixture=legacy"
	raw, err := json.Marshal(cfg)
	require.NoError(t, err)
	repo := &contentModerationTestSettingRepo{values: map[string]string{SettingKeyContentModerationConfig: string(raw)}}
	s := &ContentModerationService{settingRepo: repo}
	engine, base := "typesafe", "https://relay.example/v1"
	view, err := s.UpdateConfig(context.Background(), UpdateContentModerationConfigInput{Engine: &engine, BaseURL: &base})
	require.NoError(t, err)
	require.Equal(t, base, view.BaseURL)
	require.Equal(t, cfg.BaseURL, view.EngineConfigs["openai"].BaseURL)
	engine = "openai"
	view, err = s.UpdateConfig(context.Background(), UpdateContentModerationConfigInput{Engine: &engine})
	require.NoError(t, err)
	require.Equal(t, cfg.BaseURL, view.BaseURL)
	require.Equal(t, base, view.EngineConfigs["typesafe"].BaseURL)
}

func TestContentModerationEngineProfilesPreserveLegacy(t *testing.T) {
	repo := &contentModerationTestSettingRepo{values: map[string]string{SettingKeyContentModerationConfig: `{"enabled":true,"mode":"pre_block","api_key":"old-openai-key","base_url":"https://openai.example","model":"omni","thresholds":{"sexual":0.65},"auto_ban_enabled":true}`}}
	s := &ContentModerationService{settingRepo: repo}
	view, err := s.GetConfig(context.Background())
	require.NoError(t, err)
	require.Equal(t, "openai", view.Engine)
	require.Equal(t, 1, view.APIKeyCount)
	require.Equal(t, ContentModerationDefaultThresholds("typesafe"), view.EngineConfigs["typesafe"].Thresholds)
	engine := "typesafe"
	base := "https://typesafe.example"
	model := "jev-test"
	keys := []string{"new-typesafe-key"}
	thresholds := map[string]float64{"sexual": 0.92}
	view, err = s.UpdateConfig(context.Background(), UpdateContentModerationConfigInput{Engine: &engine, BaseURL: &base, Model: &model, APIKeys: &keys, Thresholds: &thresholds})
	require.NoError(t, err)
	require.Equal(t, base, view.BaseURL)
	require.Equal(t, 0.92, view.Thresholds["sexual"])
	require.True(t, view.AutoBanEnabled)
	require.Equal(t, "pre_block", view.Mode)
	var stored ContentModerationConfig
	require.NoError(t, json.Unmarshal([]byte(repo.values[SettingKeyContentModerationConfig]), &stored))
	require.Equal(t, "https://openai.example", stored.BaseURL)
	require.Equal(t, []string{"old-openai-key"}, stored.APIKeys)
	require.Equal(t, keys, stored.TypeSafe.APIKeys)
	serialized, err := json.Marshal(view)
	require.NoError(t, err)
	require.NotContains(t, string(serialized), "new-typesafe-key")
	require.NotContains(t, string(serialized), "old-openai-key")
	engine = "openai"
	view, err = s.UpdateConfig(context.Background(), UpdateContentModerationConfigInput{Engine: &engine})
	require.NoError(t, err)
	require.Equal(t, "omni", view.Model)
	require.Equal(t, 0.65, view.Thresholds["sexual"])
	require.Equal(t, "jev-test", view.EngineConfigs["typesafe"].Model)
	require.Equal(t, 0.92, view.EngineConfigs["typesafe"].Thresholds["sexual"])
	engine = "typesafe"
	view, err = s.UpdateConfig(context.Background(), UpdateContentModerationConfigInput{Engine: &engine, EngineConfigs: map[string]UpdateContentModerationEngineInput{"typesafe": {ClearAPIKey: true}}})
	require.NoError(t, err)
	require.Zero(t, view.APIKeyCount)
	require.Equal(t, 1, view.EngineConfigs["openai"].APIKeyCount)
}

func TestContentModerationEngineThresholdDefaultsAreIndependent(t *testing.T) {
	openai := moderationEngineDefaults(ContentModerationEngineOpenAI)
	typeSafe := moderationEngineDefaults(ContentModerationEngineTypeSafe)
	require.Len(t, openai.Thresholds, 13)
	require.Len(t, typeSafe.Thresholds, 15)
	for category, threshold := range openai.Thresholds {
		require.Equal(t, threshold, typeSafe.Thresholds[category])
	}
	typeSafe.Thresholds["sexual"] = 0.8
	require.Equal(t, 0.65, openai.Thresholds["sexual"])
	require.Equal(t, ContentModerationDefaultThresholds("typesafe"), moderationEngineDefaults(ContentModerationEngineTypeSafe).Thresholds)
}

func TestContentModerationTypeSafeAllCategoriesAndImages(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		require.Equal(t, "/v1/systemone", r.URL.Path)
		var request typesafe.Request
		require.NoError(t, json.NewDecoder(r.Body).Decode(&request))
		require.Equal(t, "需要审核的文字", request.State)
		require.Len(t, request.Questions, 15)
		answers := map[string]any{}
		for _, category := range ContentModerationCategories("typesafe") {
			q, ok := request.Questions[category]
			require.True(t, ok)
			require.NotEmpty(t, q.Instructions)
			require.Equal(t, "noul", q.Type)
			answers[category] = map[string]any{"type": "noul", "noul": 0.1}
		}
		answers["sexual"] = map[string]any{"type": "noul", "noul": 0.9}
		require.NoError(t, json.NewEncoder(w).Encode(map[string]any{"model": "jev-fixed", "answers": answers}))
	}))
	defer server.Close()
	cfg := defaultContentModerationConfig()
	cfg.Engine = "typesafe"
	cfg.BaseURL = server.URL
	cfg.Model = "jev-latest"
	cfg.APIKeys = []string{"test-key"}
	s := &ContentModerationService{httpClient: server.Client()}
	content := ContentModerationInput{Text: "需要审核的文字", Images: []string{"https://private.invalid/image.png"}}
	result, err := s.callModeration(context.Background(), cfg, content.ModerationInput())
	require.NoError(t, err)
	require.Equal(t, int32(1), calls.Load())
	require.Len(t, result.CategoryScores, 15)
	require.Equal(t, &ContentModerationEngineMeta{Engine: "typesafe", Model: "jev-fixed", RulesVersion: TypeSafeModerationRulesVersion, SkippedImages: 1, CategorySettings: mergeModerationCategorySettings("typesafe", nil, nil)}, result.EngineMeta)
	trial := buildContentModerationTestAuditResult(result, cfg)
	require.Equal(t, result.EngineMeta, trial.EngineMeta)
	_, err = s.callModeration(context.Background(), cfg, ContentModerationInput{Images: content.Images}.ModerationInput())
	require.ErrorIs(t, err, errTypeSafeImageOnlyUnaudited)
	require.Equal(t, int32(1), calls.Load())

	cfg.Mode = ContentModerationModePreBlock
	cfg.RecordNonHits = true
	repo := &contentModerationTestRepo{}
	s.repo = repo
	decision := s.checkSync(context.Background(), ContentModerationCheckInput{UserID: 9, Endpoint: "/v1/images/generations"}, cfg, ContentModerationInput{Images: content.Images}, "image-hash", nil, true)
	require.False(t, decision.Allowed)
	require.True(t, decision.Blocked)
	require.Equal(t, ContentModerationActionBlock, decision.Action)
	require.Equal(t, int32(1), calls.Load())
	require.Equal(t, "block", repo.logs[0].Action)
	require.True(t, repo.logs[0].Flagged)
	require.Empty(t, repo.logs[0].HighestCategory)
}

func TestContentModerationTypeSafeNestedProfileNormalizesTimeout(t *testing.T) {
	cfg := defaultContentModerationConfig()
	cfg.Engine = ContentModerationEngineTypeSafe
	cfg.TimeoutMS = 3000
	cfg.TypeSafe = &ContentModerationEngineConfig{APIKeys: []string{"k"}}
	runtime := cfg.effectiveEngine(cfg.Engine)
	require.Equal(t, defaultContentModerationTimeoutMS, runtime.TimeoutMS)
	require.Equal(t, "https://api.typesafe.ai", runtime.BaseURL)
	require.Equal(t, "jev-latest", runtime.Model)
	require.Equal(t, []string{"k"}, runtime.APIKeys)
}

func TestContentModerationTypeSafeFailureOpenAndKeyIsolation(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(429) }))
	defer server.Close()
	repo := &contentModerationTestRepo{}
	s := &ContentModerationService{httpClient: server.Client(), repo: repo}
	cfg := defaultContentModerationConfig()
	cfg.Engine = "typesafe"
	cfg.BaseURL = server.URL
	cfg.APIKeys = []string{"shared-key"}
	cfg.RecordNonHits = true
	decision := s.checkSync(context.Background(), ContentModerationCheckInput{UserID: 123, Model: "business-model", Provider: "business-provider"}, cfg, ContentModerationInput{Text: "normal text"}, "hash", nil, true)
	require.True(t, decision.Allowed)
	require.False(t, decision.Flagged)
	require.Equal(t, int32(1), calls.Load())
	require.Equal(t, "error", repo.logs[0].Action)
	require.False(t, repo.logs[0].Flagged)
	require.Equal(t, "business-model", repo.logs[0].Model)
	require.Equal(t, "business-provider", repo.logs[0].Provider)
	require.Equal(t, "typesafe", repo.logs[0].EngineMeta.Engine)
	require.Empty(t, repo.logs[0].EngineMeta.Model)
	require.True(t, s.isAPIKeyFrozen("shared-key", time.Now(), "typesafe"))
	require.False(t, s.isAPIKeyFrozen("shared-key", time.Now(), "openai"))
	require.Equal(t, "frozen", s.apiKeyStatuses(cfg.APIKeys, "typesafe")[0].Status)
	require.Equal(t, "unknown", s.apiKeyStatuses(cfg.APIKeys, "openai")[0].Status)
	require.Zero(t, s.preBlockAPIKeyAvailableCount(cfg))
}

func TestContentModerationTypeSafeTestDoesNotSwitchActiveEngine(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "Bearer typesafe-key", r.Header.Get("Authorization"))
		require.Equal(t, "/v1/systemone", r.URL.Path)
		answers := map[string]any{}
		for _, k := range ContentModerationCategories("typesafe") {
			answers[k] = map[string]any{"type": "noul", "noul": 0.4}
		}
		require.NoError(t, json.NewEncoder(w).Encode(map[string]any{"model": "jev-test", "answers": answers}))
	}))
	defer server.Close()
	repo := &contentModerationTestSettingRepo{values: map[string]string{}}
	cfg := defaultContentModerationConfig()
	cfg.APIKeys = []string{"openai-key"}
	cfg.TypeSafe = moderationEngineDefaults("typesafe")
	cfg.TypeSafe.APIKeys = []string{"typesafe-key"}
	cfg.TypeSafe.BaseURL = server.URL
	raw, err := json.Marshal(cfg)
	require.NoError(t, err)
	repo.values[SettingKeyContentModerationConfig] = string(raw)
	s := &ContentModerationService{settingRepo: repo, httpClient: server.Client()}
	thresholds := map[string]float64{"sexual": 0.3}
	result, err := s.TestAPIKeys(context.Background(), TestContentModerationAPIKeysInput{Engine: "typesafe", Prompt: "test", Thresholds: &thresholds})
	require.NoError(t, err)
	require.True(t, result.AuditResult.Flagged)
	require.Equal(t, "jev-test", result.AuditResult.EngineMeta.Model)
	require.Equal(t, string(raw), repo.values[SettingKeyContentModerationConfig])
}

func TestContentModerationEngineRuntimeSwitchKeepsInFlightSnapshot(t *testing.T) {
	cfg := defaultContentModerationConfig()
	cfg.APIKeys = []string{"openai-key"}
	cfg.TypeSafe = moderationEngineDefaults("typesafe")
	cfg.TypeSafe.APIKeys = []string{"typesafe-key"}
	cfg.TypeSafe.Thresholds["sexual"] = 0.91
	raw, err := json.Marshal(cfg)
	require.NoError(t, err)
	repo := &contentModerationRuntimeSettingRepo{values: map[string]string{
		SettingKeyRiskControlEnabled:      "true",
		SettingKeyContentModerationConfig: string(raw),
	}}
	s := runtimeCacheTestService(repo, time.Hour)
	old, err := s.loadRuntimeSnapshot(context.Background())
	require.NoError(t, err)
	engine := "typesafe"
	_, err = s.UpdateConfig(context.Background(), UpdateContentModerationConfigInput{Engine: &engine})
	require.NoError(t, err)
	current, err := s.loadRuntimeSnapshot(context.Background())
	require.NoError(t, err)
	require.Equal(t, "typesafe", current.config.Engine)
	require.Equal(t, []string{"typesafe-key"}, current.config.apiKeys())
	require.Equal(t, 0.91, current.config.Thresholds["sexual"])
	require.Equal(t, "openai", old.config.Engine)
	require.Equal(t, []string{"openai-key"}, old.config.apiKeys())
	status, err := s.GetStatus(context.Background())
	require.NoError(t, err)
	require.Equal(t, "typesafe", status.Engine)
	require.Equal(t, scopedModerationKeyHash("typesafe-key", "typesafe"), status.APIKeyStatuses[0].KeyHash)
}

type memoryKeyUsageStore struct {
	deltas []ContentModerationKeyUsageDelta
	snaps  map[string]ContentModerationKeyUsageSnapshot
}

func (s *memoryKeyUsageStore) AddKeyUsage(_ context.Context, delta ContentModerationKeyUsageDelta) error {
	s.deltas = append(s.deltas, delta)
	return nil
}

func (s *memoryKeyUsageStore) ListKeyUsage(context.Context, string, time.Time) (map[string]ContentModerationKeyUsageSnapshot, error) {
	return s.snaps, nil
}

func TestModerationKeyUsageRecordsProviderTokens(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(moderationAPIResponse{
			Model:   "omni",
			Results: []moderationAPIResult{{CategoryScores: map[string]float64{"sexual": 0.1}}},
			Usage:   moderationTokenUsage{InputTokens: 100000, OutputTokens: 20},
		})
	}))
	defer up.Close()
	store := &memoryKeyUsageStore{}
	svc := &ContentModerationService{httpClient: up.Client(), keyUsage: store}
	cfg := defaultContentModerationConfig()
	cfg.BaseURL = up.URL
	cfg.APIKeys = []string{"sk-usage"}
	_, err := svc.callModeration(context.Background(), cfg, "hello")
	require.NoError(t, err)
	require.Len(t, store.deltas, 1)
	require.Equal(t, int64(100000), store.deltas[0].InputTokens)
	require.Equal(t, int64(20), store.deltas[0].OutputTokens)
	require.Equal(t, int64(1), store.deltas[0].Success)
	require.Equal(t, contentModerationUsageDay(time.Now()), store.deltas[0].Day)

	hash := scopedModerationKeyHash("sk-usage")
	store.snaps = map[string]ContentModerationKeyUsageSnapshot{
		hash: {TodayCalls: 3, TodayInputTokens: 100000, TodayOutputTokens: 20, TotalCalls: 9, TotalInputTokens: 5000000, TotalOutputTokens: 40, TotalLatencyMS: 90},
	}
	loads := svc.applyPersistedKeyUsage(context.Background(), cfg.Engine, svc.preBlockAPIKeyLoads(cfg.apiKeys(), cfg.Engine))
	require.Equal(t, int64(3), loads[0].TodayCalls)
	require.Equal(t, int64(100000), loads[0].TodayInputTokens)
	require.Equal(t, int64(9), loads[0].Total)
	require.Equal(t, int64(5000000), loads[0].TotalInputTokens)
	require.Equal(t, int64(10), loads[0].AvgLatencyMS)
}

func TestPausedAPIKeyIsSkipped(t *testing.T) {
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		require.Equal(t, "Bearer sk-b", r.Header.Get("Authorization"))
		_ = json.NewEncoder(w).Encode(moderationAPIResponse{Model: "omni", Results: []moderationAPIResult{{CategoryScores: map[string]float64{"sexual": 0.1}}}})
	}))
	defer up.Close()
	s := &ContentModerationService{httpClient: up.Client(), keyHealth: map[string]*contentModerationKeyHealth{}}
	cfg := defaultContentModerationConfig()
	cfg.BaseURLs = []string{"http://paused.invalid", up.URL}
	cfg.BaseURL = cfg.BaseURLs[0]
	cfg.APIKeys = []string{"sk-a", "sk-b"}
	cfg.PausedKeyHashes = []string{scopedModerationKeyHash("sk-a", ContentModerationEngineOpenAI)}
	_, err := s.callModerationAcrossBaseURLs(context.Background(), cfg, "hello", false)
	require.NoError(t, err)
	require.Equal(t, int32(1), calls.Load())
	require.Equal(t, int64(1), s.preBlockAPIKeyAvailableCount(cfg))
}

func TestAllPausedAPIKeysSkipRemoteModerationCleanly(t *testing.T) {
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer up.Close()

	cfg := defaultContentModerationConfig()
	cfg.Enabled = true
	cfg.Mode = ContentModerationModePreBlock
	cfg.Engine = ContentModerationEngineTypeSafe
	cfg.AllGroups = true
	cfg.SampleRate = 100
	cfg.BlockedKeywords = []string{"forbidden-secret"}
	cfg.TypeSafe = &ContentModerationEngineConfig{
		BaseURLs: []string{up.URL, up.URL},
		BaseURL:  up.URL,
		APIKeys:  []string{"ts-key-1", "ts-key-2"},
		PausedKeyHashes: []string{
			scopedModerationKeyHash("ts-key-1", ContentModerationEngineTypeSafe),
			scopedModerationKeyHash("ts-key-2", ContentModerationEngineTypeSafe),
		},
	}
	rawCfg, err := json.Marshal(cfg)
	require.NoError(t, err)

	settingRepo := &contentModerationTestSettingRepo{
		values: map[string]string{
			SettingKeyRiskControlEnabled:      "true",
			SettingKeyContentModerationConfig: string(rawCfg),
		},
	}
	repo := &contentModerationTestRepo{}
	s := NewContentModerationService(settingRepo, repo, nil, nil, nil, nil, nil, nil)
	s.httpClient = up.Client()

	// Ordinary prompt: skips remote typesafe call cleanly (Allowed, ActionAllow, 0 HTTP calls, 0 preBlock errors).
	decision, err := s.Check(context.Background(), ContentModerationCheckInput{
		UserID:   1,
		Protocol: "openai_responses",
		Body:     []byte(`{"model":"gpt-5.4","input":"hello world"}`),
	})
	require.NoError(t, err)
	require.NotNil(t, decision)
	require.True(t, decision.Allowed)
	require.Equal(t, ContentModerationActionAllow, decision.Action)
	require.Equal(t, int32(0), calls.Load())
	require.Equal(t, int64(0), s.preBlockErrors.Load())
	require.Equal(t, int64(1), s.preBlockAllowed.Load())

	// Local blocked keyword still enforces before remote audit skip.
	blocked, err := s.Check(context.Background(), ContentModerationCheckInput{
		UserID:   1,
		Protocol: "openai_responses",
		Body:     []byte(`{"model":"gpt-5.4","input":"contains forbidden-secret here"}`),
	})
	require.NoError(t, err)
	require.NotNil(t, blocked)
	require.False(t, blocked.Allowed)
	require.Equal(t, ContentModerationActionKeywordBlock, blocked.Action)
	require.Equal(t, int32(0), calls.Load())
	require.Equal(t, int64(0), s.preBlockErrors.Load())
}

func TestApplyModerationAPIKeySlotsKeepsPairOrder(t *testing.T) {
	existing := []string{"sk-old-a", "sk-old-b"}
	got, err := applyModerationAPIKeySlots(existing, []ContentModerationAPIKeySlot{
		{KeepHash: scopedModerationKeyHash("sk-old-a", ContentModerationEngineOpenAI)},
		{Key: "sk-new-b"},
	}, ContentModerationEngineOpenAI)
	require.NoError(t, err)
	require.Equal(t, []string{"sk-old-a", "sk-new-b"}, got)

	empty, err := applyModerationAPIKeySlots(existing, []ContentModerationAPIKeySlot{{}, {}}, ContentModerationEngineOpenAI)
	require.NoError(t, err)
	require.Empty(t, empty)

	_, err = applyModerationAPIKeySlots(existing, []ContentModerationAPIKeySlot{{Key: "sk-a"}, {}}, ContentModerationEngineOpenAI)
	require.Error(t, err)
}

func TestContentModerationBaseURLsNormalizeRotateAndPersist(t *testing.T) {
	cfg := defaultContentModerationConfig()
	cfg.BaseURL = "https://a.example/,\nhttps://b.example/;https://a.example"
	cfg.normalize()
	require.Equal(t, "https://a.example", cfg.BaseURL)
	require.Equal(t, []string{"https://a.example", "https://b.example", "https://a.example"}, cfg.BaseURLs)

	cfg.BaseURL = "not a url"
	cfg.BaseURLs = nil
	cfg.normalize()
	require.Error(t, (&ContentModerationService{}).validateConfig(context.Background(), cfg))

	var first, second atomic.Int32
	var downAuth, upAuth atomic.Value
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		first.Add(1)
		downAuth.Store(r.Header.Get("Authorization"))
		http.Error(w, "down", http.StatusBadGateway)
	}))
	defer down.Close()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		second.Add(1)
		upAuth.Store(r.Header.Get("Authorization"))
		_ = json.NewEncoder(w).Encode(moderationAPIResponse{Model: "omni", Results: []moderationAPIResult{{CategoryScores: map[string]float64{"sexual": 0.1}}}})
	}))
	defer up.Close()

	runtime := defaultContentModerationConfig()
	runtime.Enabled = true
	runtime.BaseURL = down.URL + "\n" + up.URL
	runtime.APIKeys = []string{"sk-a", "sk-b"}
	runtime.RetryCount = 0
	runtime.normalize()
	svc := &ContentModerationService{httpClient: http.DefaultClient}
	result, err := svc.callModeration(context.Background(), runtime, "hello")
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, int32(1), first.Load())
	require.Equal(t, int32(1), second.Load())
	require.Equal(t, "Bearer sk-a", downAuth.Load())
	require.Equal(t, "Bearer sk-b", upAuth.Load())
	require.True(t, svc.isAPIKeyFrozen("sk-a", time.Now()))
	require.False(t, svc.isAPIKeyFrozen("sk-b", time.Now()))

	result, err = svc.callModeration(context.Background(), runtime, "hello")
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, int32(1), first.Load())
	require.Equal(t, int32(2), second.Load())

	mismatch := defaultContentModerationConfig()
	mismatch.BaseURL = "https://a.example\nhttps://b.example"
	mismatch.APIKeys = []string{"only-one"}
	mismatch.normalize()
	require.Error(t, (&ContentModerationService{}).validateConfig(context.Background(), mismatch))

	repo := &contentModerationTestSettingRepo{values: map[string]string{SettingKeyContentModerationConfig: `{"enabled":true,"mode":"pre_block","base_url":"https://openai.example","model":"omni"}`}}
	store := &ContentModerationService{settingRepo: repo}
	engine := ContentModerationEngineTypeSafe
	base := "https://typesafe-a.example\nhttps://typesafe-b.example"
	view, err := store.UpdateConfig(context.Background(), UpdateContentModerationConfigInput{Engine: &engine, BaseURL: &base})
	require.NoError(t, err)
	require.Equal(t, "https://typesafe-a.example", view.BaseURL)
	require.Equal(t, []string{"https://typesafe-a.example", "https://typesafe-b.example"}, view.BaseURLs)
	var stored ContentModerationConfig
	require.NoError(t, json.Unmarshal([]byte(repo.values[SettingKeyContentModerationConfig]), &stored))
	require.Equal(t, "https://openai.example", stored.BaseURL)
	require.Equal(t, []string{"https://typesafe-a.example", "https://typesafe-b.example"}, stored.TypeSafe.BaseURLs)
}

func TestDuplicateBaseURLKeepsSeparateKeyPairs(t *testing.T) {
	cfg := defaultContentModerationConfig()
	cfg.Engine = ContentModerationEngineTypeSafe
	cfg.TypeSafe = &ContentModerationEngineConfig{
		BaseURL: "https://api.typesafe.ai\nhttps://api.experientiallabs.ai\nhttps://api.typesafe.ai",
		APIKeys: []string{"sk-1", "sk-2", "sk-3"},
		Model:   "jev-latest",
	}
	require.NoError(t, (&ContentModerationService{}).validateConfig(context.Background(), cfg))
	require.Equal(t, []string{"https://api.typesafe.ai", "https://api.experientiallabs.ai", "https://api.typesafe.ai"}, cfg.TypeSafe.BaseURLs)
	require.Equal(t, []string{"sk-1", "sk-2", "sk-3"}, cfg.TypeSafe.APIKeys)

	repo := &contentModerationTestSettingRepo{values: map[string]string{SettingKeyContentModerationConfig: `{"enabled":true,"mode":"pre_block","engine":"typesafe","base_url":"https://api.typesafe.ai","model":"jev-latest"}`}}
	store := &ContentModerationService{settingRepo: repo}
	engine := ContentModerationEngineTypeSafe
	base := "https://api.typesafe.ai\nhttps://api.experientiallabs.ai\nhttps://api.typesafe.ai"
	slots := []ContentModerationAPIKeySlot{{Key: "sk-1"}, {Key: "sk-2"}, {Key: "sk-1"}}
	_, err := store.UpdateConfig(context.Background(), UpdateContentModerationConfigInput{Engine: &engine, BaseURL: &base, APIKeySlots: &slots})
	require.NoError(t, err)
	var stored ContentModerationConfig
	require.NoError(t, json.Unmarshal([]byte(repo.values[SettingKeyContentModerationConfig]), &stored))
	require.Equal(t, []string{"https://api.typesafe.ai", "https://api.experientiallabs.ai", "https://api.typesafe.ai"}, stored.TypeSafe.BaseURLs)
	require.Equal(t, []string{"sk-1", "sk-2", "sk-1"}, stored.TypeSafe.APIKeys)
}
