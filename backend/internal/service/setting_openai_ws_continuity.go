package service

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"
)

// Switches are global. Each recovery still verifies the original request identity.
type OpenAIWSContinuitySettings struct {
	HTTPRecovery    bool `json:"http_recovery"`
	TurnRecovery    bool `json:"turn_recovery"`
	HistoryRecovery bool `json:"history_recovery"`
}

type openAIWSContinuityCache struct {
	sync.Mutex
	policy  OpenAIWSContinuitySettings
	expires time.Time
}

func (s *SettingService) GetOpenAIWSContinuity(ctx context.Context) (OpenAIWSContinuitySettings, error) {
	var p OpenAIWSContinuitySettings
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
	return p, nil
}

func (s *SettingService) SetOpenAIWSContinuity(ctx context.Context, p OpenAIWSContinuitySettings) error {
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
