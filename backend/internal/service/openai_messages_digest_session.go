package service

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
)

type openAICompatAnthropicDigestBinding struct {
	PromptCacheKey string
	ExpiresAt      time.Time
}

func buildOpenAICompatAnthropicDigestChain(req *apicompat.AnthropicRequest) string {
	if req == nil {
		return ""
	}

	parts := make([]string, 0, len(req.Messages)+1)
	if system := bytes.TrimSpace(req.System); len(system) > 0 && !bytes.Equal(system, []byte("null")) {
		parts = append(parts, "s:"+shortHash(req.System))
	}
	for _, msg := range req.Messages {
		content := msg.Content
		if len(bytes.TrimSpace(content)) == 0 {
			continue
		}
		prefix := "u"
		if strings.TrimSpace(msg.Role) == "assistant" {
			prefix = "a"
		}
		parts = append(parts, prefix+":"+shortHash(content))
	}
	return strings.Join(parts, "-")
}

func openAICompatAnthropicDigestNamespace(account *Account, cAPIKeyID int64) string {
	if account == nil || account.ID <= 0 {
		return ""
	}
	return fmt.Sprintf("%d|%d|", account.ID, cAPIKeyID)
}

func (s *OpenAIGatewayService) findOpenAICompatAnthropicDigestPromptCacheKey(account *Account, cAPIKeyID int64, digestChain string) (promptCacheKey string, matchedChain string) {
	if s == nil || digestChain == "" {
		return "", ""
	}
	ns := openAICompatAnthropicDigestNamespace(account, cAPIKeyID)
	if ns == "" {
		return "", ""
	}
	// Probe the full key first. On a miss, hash every prefix incrementally;
	// rebuilding and hashing ns+chain for every shorter prefix was quadratic.
	data := []byte(digestChain)
	now := time.Now()
	lookup := func(sum []byte) string {
		s.compatDigestMu.RLock()
		b := s.openaiCompatAnthropicDigestSessions[string(sum)]
		s.compatDigestMu.RUnlock()
		if b.ExpiresAt.After(now) {
			return b.PromptCacheKey
		}
		return ""
	}
	h := sha256.New()
	var sum [sha256.Size]byte
	// New turns usually append only a user message and an assistant reply.
	end := len(data)
	for probe := 0; probe < 3; probe++ {
		h.Reset()
		h.Write([]byte(ns))
		h.Write(data[:end])
		if key := lookup(h.Sum(sum[:0])); key != "" {
			return key, digestChain[:end]
		}
		end = bytes.LastIndexByte(data[:end], '-')
		if end < 0 {
			return "", ""
		}
	}
	h.Reset()
	h.Write([]byte(ns))
	remaining := data[:end+1]
	for offset := 0; offset < len(remaining); {
		i := bytes.IndexByte(remaining[offset:], '-')
		if i < 0 {
			break
		}
		end := offset + i
		h.Write(data[offset:end])
		if key := lookup(h.Sum(sum[:0])); key != "" {
			promptCacheKey, matchedChain = key, digestChain[:end]
		}
		h.Write(data[end : end+1])
		offset = end + 1
	}
	return promptCacheKey, matchedChain
}

func (s *OpenAIGatewayService) bindOpenAICompatAnthropicDigestPromptCacheKey(account *Account, cAPIKeyID int64, digestChain, promptCacheKey, oldDigestChain string) {
	if s == nil || digestChain == "" || strings.TrimSpace(promptCacheKey) == "" {
		return
	}
	ns := openAICompatAnthropicDigestNamespace(account, cAPIKeyID)
	if ns == "" {
		return
	}
	binding := openAICompatAnthropicDigestBinding{
		PromptCacheKey: strings.TrimSpace(promptCacheKey),
		ExpiresAt:      time.Now().Add(s.openAIWSResponseStickyTTL()),
	}
	sum := sha256.Sum256([]byte(ns + digestChain))
	var old [sha256.Size]byte
	removeOld := oldDigestChain != "" && oldDigestChain != digestChain
	if removeOld {
		old = sha256.Sum256([]byte(ns + oldDigestChain))
	}
	s.compatDigestMu.Lock()
	defer s.compatDigestMu.Unlock()
	if s.openaiCompatAnthropicDigestSessions == nil {
		s.openaiCompatAnthropicDigestSessions = make(map[string]openAICompatAnthropicDigestBinding)
	}
	if removeOld && s.openaiCompatAnthropicDigestSessions[string(old[:])].PromptCacheKey == binding.PromptCacheKey {
		delete(s.openaiCompatAnthropicDigestSessions, string(old[:]))
	}
	key := string(sum[:])
	ensureBindingCapacity(s.openaiCompatAnthropicDigestSessions, key, compatBindingLimit)
	s.openaiCompatAnthropicDigestSessions[key] = binding
}

func promptCacheKeyFromAnthropicDigest(digestChain string) string {
	if strings.TrimSpace(digestChain) == "" {
		return ""
	}
	return "anthropic-digest-" + hashSensitiveValueForLog(digestChain)
}

func promptCacheKeyFromAnthropicMetadataSession(req *apicompat.AnthropicRequest) string {
	if req == nil || len(req.Metadata) == 0 {
		return ""
	}
	var metadata struct {
		UserID string `json:"user_id"`
	}
	if err := json.Unmarshal(req.Metadata, &metadata); err != nil {
		return ""
	}
	parsed := ParseMetadataUserID(metadata.UserID)
	if parsed == nil || strings.TrimSpace(parsed.SessionID) == "" {
		return ""
	}
	seed := strings.Join([]string{
		"anthropic-metadata",
		strings.TrimSpace(parsed.DeviceID),
		strings.TrimSpace(parsed.AccountUUID),
		strings.TrimSpace(parsed.SessionID),
	}, "|")
	return "anthropic-metadata-" + hashSensitiveValueForLog(seed)
}
