package repository

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
)

// All keys share the authenticated principal's cluster slot. A collision
// consumes none of the remaining batch. No request bodies enter Redis.
var claimOpenAIWSRepair = redis.NewScript(`
local count = tonumber(ARGV[3])
for i = 1, count do
 if redis.call('EXISTS', KEYS[i]) == 1 then return 0 end
end
for i = count + 1, #KEYS do
 local value = redis.call('GET', KEYS[i])
 local expected = ARGV[i - count + 3]
 if expected == '' then
  if value ~= false then return -1 end
 elseif value ~= expected then
  return -1
 end
end
for i = 1, count do
 redis.call('SET', KEYS[i], ARGV[1], 'PX', ARGV[2])
end
return 1
`)

func (c *gatewayCache) ClaimOpenAIWSRepair(ctx context.Context, scopes []string, proofs map[string]string, digest string, ttl time.Duration) (bool, error) {
	if _, err := openAIAgentRecoveryKey(digest); err != nil || len(scopes) == 0 || ttl < time.Millisecond {
		return false, errors.New("invalid WS recovery claim")
	}
	keys, err := openAIWSRepairKeys(scopes)
	if err != nil {
		return false, err
	}
	args := []any{digest, min(ttl, service.OpenAIReadableShadowTTL).Milliseconds(), len(keys)}
	principal, _, _ := strings.Cut(scopes[0], ":")
	for scope, expected := range proofs {
		key, _, err := openAIToolProvenanceKeys(scope)
		if err != nil || !strings.HasPrefix(scope, principal+":") || len(expected) > service.OpenAIToolProvenanceMaxBytes {
			return false, errors.New("invalid WS recovery tool proof")
		}
		keys = append(keys, key)
		args = append(args, expected)
	}
	result, err := claimOpenAIWSRepair.Run(ctx, c.rdb, keys, args...).Int()
	if err != nil {
		return false, err
	}
	if result == -1 {
		return false, service.ErrOpenAIWSProofChanged
	}
	return result == 1, nil
}

func (c *gatewayCache) HasOpenAIWSRepair(ctx context.Context, scopes []string) (bool, error) {
	n, err := c.countOpenAIWSRepairs(ctx, scopes)
	return n > 0, err
}

func (c *gatewayCache) HasAllOpenAIWSRepairs(ctx context.Context, scopes []string) (bool, error) {
	n, err := c.countOpenAIWSRepairs(ctx, scopes)
	return n == int64(len(scopes)), err
}

func (c *gatewayCache) countOpenAIWSRepairs(ctx context.Context, scopes []string) (int64, error) {
	keys, err := openAIWSRepairKeys(scopes)
	if err != nil {
		return 0, err
	}
	return c.rdb.Exists(ctx, keys...).Result()
}

func openAIWSRepairKeys(scopes []string) ([]string, error) {
	if len(scopes) == 0 {
		return nil, errors.New("empty WS recovery scope")
	}
	keys := make([]string, 0, len(scopes))
	principal, _, _ := strings.Cut(scopes[0], ":")
	for _, scope := range scopes {
		key, _, err := openAIAgentShadowEpochKeys(scope)
		if err != nil || !strings.HasPrefix(scope, principal+":") {
			return nil, errors.New("invalid WS recovery scope")
		}
		keys = append(keys, strings.Replace(key, "openai_agent_shadow_epoch:", "openai_ws_repair:", 1))
	}
	return keys, nil
}
