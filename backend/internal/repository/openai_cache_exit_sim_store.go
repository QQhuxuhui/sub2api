package repository

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
)

// openAICacheExitSimStore keeps the exit cache simulation's state in Redis:
// per session the last successful completion time, per response its
// completion time and input+output tokens (service/openai_cache_exit_sim.go).
type openAICacheExitSimStore struct {
	rdb *redis.Client
}

// NewOpenAICacheExitSimStore builds the Redis implementation.
func NewOpenAICacheExitSimStore(rdb *redis.Client) service.OpenAICacheExitSimStore {
	return &openAICacheExitSimStore{rdb: rdb}
}

// ExitStore lets the wiring publish the exit store from the by-user store,
// which shares its Redis client (no new provider in the generated wiring).
func (s *openAICacheSimUserStore) ExitStore() service.OpenAICacheExitSimStore {
	return NewOpenAICacheExitSimStore(s.rdb)
}

const openAICacheExitSimTTL = 24 * time.Hour

func openAICacheExitSimSessionKey(key string) string {
	return "openai:cachesim:exit:t:" + key
}

func openAICacheExitSimResponseKey(key string) string {
	return "openai:cachesim:exit:r:" + key
}

// KEYS[1]=session (may be absent), KEYS[2]=response (may be absent).
// ARGV: 1 ts_ms, 2 in+out, 3 ttl_s, 4 has_session ("1"/"0"), 5 has_response.
// The session time only moves forward.
var openAICacheExitSimCommitScript = redis.NewScript(`
local ts = tonumber(ARGV[1])
local ttl = tonumber(ARGV[3])
local idx = 1
if ARGV[4] == '1' then
  local key = KEYS[idx]
  idx = idx + 1
  local cur = tonumber(redis.call('GET', key) or '0') or 0
  if ts > cur then
    redis.call('SET', key, ARGV[1], 'EX', ttl)
  else
    redis.call('EXPIRE', key, ttl)
  end
end
if ARGV[5] == '1' then
  redis.call('SET', KEYS[idx], ARGV[1] .. ',' .. ARGV[2], 'EX', ttl)
end
return 1
`)

func (s *openAICacheExitSimStore) Read(ctx context.Context, sessionKey, responseKey string) (service.OpenAICacheExitSimSnapshot, error) {
	var snap service.OpenAICacheExitSimSnapshot
	if s == nil || s.rdb == nil {
		return snap, errors.New("redis unavailable")
	}
	keys := make([]string, 0, 2)
	if sessionKey != "" {
		keys = append(keys, openAICacheExitSimSessionKey(sessionKey))
	}
	if responseKey != "" {
		keys = append(keys, openAICacheExitSimResponseKey(responseKey))
	}
	if len(keys) == 0 {
		return snap, nil
	}
	values, err := s.rdb.MGet(ctx, keys...).Result()
	if err != nil {
		return snap, err
	}
	idx := 0
	if sessionKey != "" {
		if ts, ok := parseOpenAICacheExitSimInt(values[idx]); ok && ts > 0 {
			snap.SessionTS, snap.HasSession = ts, true
		}
		idx++
	}
	if responseKey != "" {
		if raw, ok := values[idx].(string); ok {
			tsPart, sizePart, found := strings.Cut(raw, ",")
			ts, err1 := strconv.ParseInt(tsPart, 10, 64)
			size, err2 := strconv.Atoi(sizePart)
			if found && err1 == nil && err2 == nil && ts > 0 && size >= 0 {
				snap.RespTS, snap.RespInOut, snap.HasResp = ts, size, true
			}
		}
	}
	return snap, nil
}

func parseOpenAICacheExitSimInt(v any) (int64, bool) {
	raw, ok := v.(string)
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	return n, err == nil
}

func (s *openAICacheExitSimStore) Commit(ctx context.Context, sessionKey, responseKey string, tsMillis int64, inOut int) error {
	if s == nil || s.rdb == nil {
		return errors.New("redis unavailable")
	}
	if sessionKey == "" && responseKey == "" {
		return nil
	}
	keys := make([]string, 0, 2)
	hasSession, hasResponse := "0", "0"
	if sessionKey != "" {
		keys = append(keys, openAICacheExitSimSessionKey(sessionKey))
		hasSession = "1"
	}
	if responseKey != "" {
		keys = append(keys, openAICacheExitSimResponseKey(responseKey))
		hasResponse = "1"
	}
	return openAICacheExitSimCommitScript.Run(ctx, s.rdb, keys,
		tsMillis, max(inOut, 0), int(openAICacheExitSimTTL/time.Second), hasSession, hasResponse).Err()
}
