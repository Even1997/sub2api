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
	refresh chan struct{}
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
	if done := s.wsContinuity.refresh; done != nil {
		close(done) // Wake waiters without waiting for a stale read.
		s.wsContinuity.refresh = nil
	}
	s.wsContinuity.Unlock()
	return nil
}

// Refresh at most once per cache window for new HTTP requests and sockets. A failed refresh never extends a previous grant.
func (s *SettingService) openAIWSContinuityPolicy(ctx context.Context) OpenAIWSContinuitySettings {
	if s == nil || s.settingRepo == nil || ctx.Err() != nil {
		return OpenAIWSContinuitySettings{}
	}
	c := &s.wsContinuity
	for {
		c.Lock()
		if time.Now().Before(c.expires) {
			p := c.policy
			c.Unlock()
			return p
		}
		done := c.refresh
		if done == nil {
			done = make(chan struct{})
			c.refresh = done
			go s.refreshOpenAIWSContinuity(context.WithoutCancel(ctx), done)
		}
		c.Unlock()
		select {
		case <-ctx.Done():
			return OpenAIWSContinuitySettings{}
		case <-done:
			if ctx.Err() != nil {
				return OpenAIWSContinuitySettings{}
			}
		}
	}
}

// A shared read owns its timeout. A departing caller cannot disable recovery
// for other sessions, and an admin save invalidates the old generation.
func (s *SettingService) refreshOpenAIWSContinuity(ctx context.Context, done chan struct{}) {
	readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	p, err := s.GetOpenAIWSContinuity(readCtx)
	c := &s.wsContinuity
	c.Lock()
	defer c.Unlock()
	if c.refresh != done {
		return
	}
	close(done)
	c.refresh = nil
	if err != nil {
		c.policy = OpenAIWSContinuitySettings{}
		c.expires = time.Now().Add(time.Second)
	} else {
		c.policy = p
		c.expires = time.Now().Add(15 * time.Second)
	}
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
