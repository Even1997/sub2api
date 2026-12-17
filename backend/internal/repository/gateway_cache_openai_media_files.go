package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

var _ service.OpenAIMediaFileStore = (*gatewayCache)(nil)

const openAIMediaFileOwnerPrefix = "openai_media_file_owner:"

func openAIMediaFileOwner(userID, accountID int64) string {
	return fmt.Sprintf("%d|%d|%s", userID, accountID, service.PlatformOpenAI)
}

func openAIMediaUserFileIndex(userID int64) string {
	return "openai_media_files:" + strconv.FormatInt(userID, 10)
}

func openAIMediaFileKeys(userID, accountID int64, id string) []string {
	index := openAIMediaUserFileIndex(userID)
	return []string{openAIMediaFileOwnerPrefix + id + ":" + strconv.FormatInt(accountID, 10), index + ":" + id, index, openAIMediaUploadHolds(userID)}
}

// Commit ownership, size and list membership together. IDs must be unique
// per user and per provider account, even across concurrent uploads.
var saveOpenAIMediaFile = redis.NewScript(`
local reserved=redis.call('HGET',KEYS[4],ARGV[1])
if not reserved or reserved~=ARGV[2] then return 0 end
if redis.call('EXISTS',KEYS[1],KEYS[2])~=0 then return 0 end
local now=tonumber(redis.call('TIME')[1])
if ARGV[5]~='+inf' and tonumber(ARGV[5])<=now then return 0 end
redis.call('SET',KEYS[1],ARGV[3])
redis.call('SET',KEYS[2],ARGV[4])
if ARGV[5]~='+inf' then
 redis.call('EXPIREAT',KEYS[1],ARGV[5])
 redis.call('EXPIREAT',KEYS[2],ARGV[5])
end
redis.call('ZREMRANGEBYSCORE',KEYS[3],'-inf',now)
redis.call('ZADD',KEYS[3],ARGV[5],ARGV[6])
redis.call('HDEL',KEYS[4],ARGV[1])
return 1
`)

func (c *gatewayCache) CommitOpenAIMediaFileUpload(ctx context.Context, userID int64, file service.OpenAIMediaFile, token string) error {
	if token == "" || userID <= 0 || file.AccountID <= 0 || file.ID == "" || file.Origin == "" || file.Bytes < 0 {
		return errors.New("invalid OpenAI file reservation")
	}
	data, err := json.Marshal(file)
	if err != nil {
		return err
	}
	deadline := "+inf"
	if file.ExpiresAt != 0 {
		deadline = strconv.FormatInt(file.ExpiresAt, 10)
	}
	ok, err := saveOpenAIMediaFile.Run(ctx, c.rdb, openAIMediaFileKeys(userID, file.AccountID, file.ID), token, file.Bytes, openAIMediaFileOwner(userID, file.AccountID), data, deadline, file.ID).Int()
	if err == nil && ok != 1 {
		return errors.New("OpenAI file binding changed")
	}
	return err
}

func (c *gatewayCache) LookupOpenAIMediaFiles(ctx context.Context, userID int64, ids []string) (map[string]service.OpenAIMediaFile, error) {
	files := make(map[string]service.OpenAIMediaFile, len(ids))
	if userID <= 0 || len(ids) == 0 {
		return files, nil
	}
	index := openAIMediaUserFileIndex(userID)
	keys := make([]string, len(ids))
	for i, id := range ids {
		keys[i] = index + ":" + id
	}
	values, err := c.rdb.MGet(ctx, keys...).Result()
	if err != nil {
		return nil, err
	}
	for i, value := range values {
		if raw, ok := value.(string); ok {
			var f service.OpenAIMediaFile
			if err := json.Unmarshal([]byte(raw), &f); err != nil {
				return nil, err
			}
			if f.Origin != "" {
				files[ids[i]] = f
			}
		}
	}
	return files, nil
}

// Each user has at most 100 files. Sort the bounded set rather than
// maintaining independent Redis indexes for every sort order.
func (c *gatewayCache) ListOpenAIMediaFiles(ctx context.Context, userID int64, page service.OpenAIMediaFilePage) ([]service.OpenAIMediaFile, error) {
	if userID <= 0 || page.Limit < 1 || page.Limit > 1000 {
		return nil, errors.New("invalid file list")
	}
	now := time.Now().Unix()
	ids, err := c.rdb.ZRangeByScore(ctx, openAIMediaUserFileIndex(userID), &redis.ZRangeBy{Min: "(" + strconv.FormatInt(now, 10), Max: "+inf", Count: service.OpenAIMediaFileMaxCount}).Result()
	if err != nil {
		return nil, err
	}
	records, err := c.LookupOpenAIMediaFiles(ctx, userID, ids)
	if err != nil {
		return nil, err
	}
	files := make([]service.OpenAIMediaFile, 0, len(records))
	for _, f := range records {
		if f.ExpiresAt == 0 || f.ExpiresAt > now {
			files = append(files, f)
		}
	}
	slices.SortFunc(files, func(a, b service.OpenAIMediaFile) int {
		order := a.CreatedAt.Compare(b.CreatedAt)
		if order == 0 {
			order = strings.Compare(a.ID, b.ID)
		}
		if page.Descending {
			return -order
		}
		return order
	})
	if page.Cursor != "" {
		i := slices.IndexFunc(files, func(f service.OpenAIMediaFile) bool { return f.ID == page.Cursor })
		if i < 0 {
			return nil, service.ErrOpenAIMediaFileCursor
		}
		files = files[i+1:]
	}
	return files[:min(len(files), page.Limit+1)], nil
}

var deleteOpenAIMediaFile = redis.NewScript(`
if redis.call('GET',KEYS[1])~=ARGV[1] then return 0 end
local metadata=redis.call('GET',KEYS[2])
if not metadata or cjson.decode(metadata).account_id~=ARGV[2] then return 0 end
redis.call('DEL',KEYS[1],KEYS[2])
redis.call('ZREM',KEYS[3],ARGV[3])
return 1
`)

func (c *gatewayCache) DeleteOpenAIMediaFile(ctx context.Context, userID, accountID int64, id string) error {
	ok, err := deleteOpenAIMediaFile.Run(ctx, c.rdb, openAIMediaFileKeys(userID, accountID, id), openAIMediaFileOwner(userID, accountID), accountID, id).Int()
	if err == nil && ok != 1 {
		return errors.New("OpenAI file binding changed")
	}
	return err
}

func openAIMediaUploadHolds(userID int64) string {
	return "openai_media_upload_holds:" + strconv.FormatInt(userID, 10)
}

// Count existing records at admission; no lazy migration/counter can omit old
// files. All gateways serialize admission and commit in Redis. The hard scan
// bound fails closed on unexpectedly large legacy inventories.
var reserveOpenAIMediaFileUpload = redis.NewScript(`
local now = tonumber(redis.call('TIME')[1])
redis.call('ZREMRANGEBYSCORE', KEYS[1], '-inf', now)
local ids = redis.call('ZRANGEBYSCORE', KEYS[1], now, '+inf', 'LIMIT', 0, tonumber(ARGV[5]) + 1)
if #ids > tonumber(ARGV[5]) or redis.call('HLEN', KEYS[2]) > tonumber(ARGV[5]) then return -1 end
local count, bytes = 0, 0
for _, id in ipairs(ids) do
  local raw = redis.call('GET', KEYS[1]..':'..id)
  if not raw then return -2 end
  local ok, file = pcall(cjson.decode, raw)
  if not ok or type(file) ~= 'table' or type(file.Bytes) ~= 'number' or file.Bytes < 0 then return -2 end
  if not file.ExpiresAt or file.ExpiresAt == 0 or file.ExpiresAt > now then
    count = count + 1
    bytes = bytes + file.Bytes
  end
end
for _, raw in ipairs(redis.call('HVALS', KEYS[2])) do
  local size = tonumber(raw)
  if not size or size < 0 then return -2 end
  count = count + 1
  bytes = bytes + size
end
if count + 1 > tonumber(ARGV[2]) or bytes + tonumber(ARGV[1]) > tonumber(ARGV[3]) then return -1 end
if redis.call('HSETNX', KEYS[2], ARGV[4], ARGV[1]) ~= 1 then return -2 end
return 1
`)

func (c *gatewayCache) ReserveOpenAIMediaFileUpload(ctx context.Context, userID, size int64, maxFiles int, maxBytes int64) (string, error) {
	if userID <= 0 || size < 0 || maxFiles < 1 || maxFiles > service.OpenAIMediaFileMaxCount || maxBytes < 1 || maxBytes > 1<<50 {
		return "", errors.New("invalid OpenAI upload quota")
	}
	token := uuid.NewString()
	result, err := reserveOpenAIMediaFileUpload.Run(ctx, c.rdb, []string{openAIMediaUserFileIndex(userID), openAIMediaUploadHolds(userID)},
		size, maxFiles, maxBytes, token, service.OpenAIMediaFileMaxCount).Int()
	if err != nil {
		return "", err
	}
	if result == -1 {
		return "", service.ErrOpenAIMediaFileQuota
	}
	if result != 1 {
		return "", errors.New("OpenAI file quota inventory is incomplete")
	}
	return token, nil
}

func (c *gatewayCache) ReleaseOpenAIMediaFileUpload(ctx context.Context, userID int64, token string) error {
	if userID <= 0 || token == "" {
		return errors.New("invalid OpenAI upload reservation")
	}
	return c.rdb.HDel(ctx, openAIMediaUploadHolds(userID), token).Err()
}
