package service

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"
)

// Both lists must match. No empty or wildcard scope can enable recovery.
type OpenAIWSContinuitySettings struct {
	HTTPRecovery    bool    `json:"http_recovery"`
	TurnRecovery    bool    `json:"turn_recovery"`
	HistoryRecovery bool    `json:"history_recovery"`
	GroupIDs        []int64 `json:"group_ids"`
	APIKeyIDs       []int64 `json:"api_key_ids"`
}

func (p OpenAIWSContinuitySettings) Validate() error {
	for _, ids := range [][]int64{p.GroupIDs, p.APIKeyIDs} {
		if (p.HTTPRecovery || p.TurnRecovery || p.HistoryRecovery) && len(ids) == 0 {
			return errors.New("both group_ids and api_key_ids are required for recovery")
		}
		for _, id := range ids {
			if id <= 0 {
				return errors.New("group and API key IDs must be positive")
			}
		}
	}
	return nil
}

func (p OpenAIWSContinuitySettings) matches(group, key int64) bool {
	return (p.HTTPRecovery || p.TurnRecovery || p.HistoryRecovery) && group > 0 && key > 0 &&
		slices.Contains(p.GroupIDs, group) && slices.Contains(p.APIKeyIDs, key)
}

type openAIWSContinuityCache struct {
	sync.Mutex
	policy  OpenAIWSContinuitySettings
	expires time.Time
}

func (s *SettingService) GetOpenAIWSContinuity(ctx context.Context) (OpenAIWSContinuitySettings, error) {
	p := OpenAIWSContinuitySettings{GroupIDs: []int64{}, APIKeyIDs: []int64{}}
	value, err := s.settingRepo.GetValue(ctx, SettingKeyOpenAIWSContinuity)
	if errors.Is(err, ErrSettingNotFound) || (err == nil && value == "") {
		return p, nil
	}
	if err != nil {
		return OpenAIWSContinuitySettings{}, err
	}
	if err = json.Unmarshal([]byte(value), &p); err != nil {
		return OpenAIWSContinuitySettings{}, err
	}
	return p, p.Validate()
}

func (s *SettingService) SetOpenAIWSContinuity(ctx context.Context, p OpenAIWSContinuitySettings) error {
	if err := p.Validate(); err != nil {
		return err
	}
	p.GroupIDs = append([]int64{}, p.GroupIDs...)
	p.APIKeyIDs = append([]int64{}, p.APIKeyIDs...)
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if err = s.settingRepo.Set(ctx, SettingKeyOpenAIWSContinuity, string(data)); err != nil {
		return err
	}
	// Invalidate instead of publishing a value after a racing admin save.
	s.wsContinuity.Lock()
	s.wsContinuity.expires = time.Time{}
	s.wsContinuity.Unlock()
	return nil
}

// Refresh at most once per cache window for new HTTP requests and sockets. A failed refresh never extends a previous grant.
func (s *SettingService) openAIWSContinuityPolicy(ctx context.Context) OpenAIWSContinuitySettings {
	if s == nil || s.settingRepo == nil || ctx.Err() != nil {
		return OpenAIWSContinuitySettings{}
	}
	c := &s.wsContinuity
	c.Lock()
	defer c.Unlock()
	if time.Now().Before(c.expires) {
		return c.policy
	}
	readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	p, err := s.GetOpenAIWSContinuity(readCtx)
	if err != nil {
		c.policy = OpenAIWSContinuitySettings{}
		c.expires = time.Now().Add(time.Second)
	} else {
		c.policy = p
		c.expires = time.Now().Add(15 * time.Second)
	}
	return c.policy
}

// The panel distinguishes configured switches from server prerequisites.
// An eligible account, session and payload are still required at runtime.
func (s *SettingService) OpenAIWSContinuityPrerequisites(ctx context.Context) (httpReady, pool, history bool) {
	httpReady = s.IsOpenAI409OmitEncryptedHistoryEnabled(ctx)
	pool = httpReady && s.cfg != nil && s.cfg.Gateway.OpenAIWS.Enabled && s.cfg.Gateway.OpenAIWS.OAuthEnabled &&
		s.cfg.Gateway.OpenAIWS.ModeRouterV2Enabled && s.cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 &&
		!s.cfg.Gateway.OpenAIWS.ForceHTTP && !s.cfg.Runtime.WSNodeOwner.Enabled
	return httpReady, pool, pool && s.cfg.OpenAIWSClientHistoryRecoveryEnabled()
}
