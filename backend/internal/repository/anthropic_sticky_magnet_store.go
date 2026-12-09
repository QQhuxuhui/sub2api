package repository

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
)

// Redis side of the Anthropic sticky magnet. The binding key repeats the
// format of buildSessionKey in gateway_cache.go (sticky_session:{gid}:{hash});
// TestStickyMagnetStoreKeyMatchesGatewayCache keeps the two in step.

const (
	stickyMagnetCooldownPrefix   = "sticky_magnet_cd:"
	stickyMagnetObservePrefix    = "sticky_magnet_obs:"
	stickyMagnetModelFailPrefix  = "sticky_magnet_fail:"
	stickyMagnetSessionResPrefix = "sticky_magnet_sres:"
	stickyMagnetAccountResPrefix = "sticky_magnet_acct:"
)

type anthropicStickyMagnetStore struct {
	rdb *redis.Client
}

// NewAnthropicStickyMagnetStore builds the store.
func NewAnthropicStickyMagnetStore(rdb *redis.Client) service.AnthropicStickyMagnetStore {
	if rdb == nil {
		return nil
	}
	return &anthropicStickyMagnetStore{rdb: rdb}
}

func stickyMagnetBindingKey(groupID int64, sessionHash string) string {
	return fmt.Sprintf("%s%d:%s", stickySessionPrefix, groupID, sessionHash)
}

func stickyMagnetCooldownKey(groupID int64, sessionHash string) string {
	return fmt.Sprintf("%s%d:%s", stickyMagnetCooldownPrefix, groupID, sessionHash)
}

func stickyMagnetObserveKey(groupID int64, sessionHash string) string {
	return fmt.Sprintf("%s%d:%s", stickyMagnetObservePrefix, groupID, sessionHash)
}

func stickyMagnetModelFailKey(accountID int64, model string) string {
	return fmt.Sprintf("%s%d:%s", stickyMagnetModelFailPrefix, accountID, model)
}

func stickyMagnetSessionResultsKey(groupID int64, sessionHash string, accountID int64) string {
	return fmt.Sprintf("%s%d:%s:%d", stickyMagnetSessionResPrefix, groupID, sessionHash, accountID)
}

func stickyMagnetAccountResultsKey(accountID int64) string {
	return fmt.Sprintf("%s%d", stickyMagnetAccountResPrefix, accountID)
}

func ttlMillis(ttl time.Duration) int64 {
	ms := ttl.Milliseconds()
	if ms <= 0 {
		ms = 1
	}
	return ms
}

// KEYS[1] binding; ARGV[1] expected ("" = absent), ARGV[2] new, ARGV[3] ttl ms.
var stickyMagnetCompareAndSetScript = redis.NewScript(`
local cur = redis.call('GET', KEYS[1])
if ARGV[1] == '' then
  if cur then return 0 end
else
  if cur ~= ARGV[1] then return 0 end
end
redis.call('SET', KEYS[1], ARGV[2], 'PX', ARGV[3])
return 1
`)

// KEYS[1] binding; ARGV[1] expected, ARGV[2] ttl ms.
var stickyMagnetCompareAndExpireScript = redis.NewScript(`
if redis.call('GET', KEYS[1]) ~= ARGV[1] then return 0 end
redis.call('PEXPIRE', KEYS[1], ARGV[2])
return 1
`)

// KEYS[1] binding; ARGV[1] expected.
var stickyMagnetCompareAndDeleteScript = redis.NewScript(`
if redis.call('GET', KEYS[1]) ~= ARGV[1] then return 0 end
redis.call('DEL', KEYS[1])
return 1
`)

// stickyMagnetResultsLua counts a results list (entries "f:<ms>"/"s:<ms>"
// at or after windowStart): session_tripped is the session rule,
// account_tripped the account rule (service.stickyMagnetAccountWindowTripped:
// enough entries and f*100 >= n*percent).
const stickyMagnetResultsLua = `
local function count_results(key, size, window_start)
  local items = redis.call('LRANGE', key, 0, size - 1)
  local f, s = 0, 0
  for _, it in ipairs(items) do
    local ts = tonumber(string.sub(it, 3))
    if ts and ts >= window_start then
      if string.sub(it, 1, 1) == 'f' then f = f + 1 else s = s + 1 end
    end
  end
  return f, s
end
local function session_tripped(key, size, window_start, fail_min)
  local f, s = count_results(key, size, window_start)
  return f >= fail_min and f > s
end
local function account_tripped(key, size, window_start, min_samples, fail_percent)
  if size <= 0 or min_samples <= 0 then return false end
  local f, s = count_results(key, size, window_start)
  local n = f + s
  return n >= min_samples and f * 100 >= n * fail_percent
end
`

// KEYS[1] binding, KEYS[2] cooldown, KEYS[3] target account+model streak,
// KEYS[4] session results on the target, KEYS[5] target account results;
// ARGV[1] expected old, ARGV[2] new, ARGV[3] binding ttl ms, ARGV[4]
// cooldown ms, ARGV[5] model fail threshold, ARGV[6] window size, ARGV[7]
// window start ms, ARGV[8] session fail min, ARGV[9] account window size,
// ARGV[10] account min samples, ARGV[11] account fail percent (the account
// rule is skipped unless ARGV[9] and ARGV[10] are positive).
// Returns 0 ok, 1 already, 2 cooldown, 3 conflict, 4 unhealthy.
var stickyMagnetCommitReturnScript = redis.NewScript(stickyMagnetResultsLua + `
if tonumber(redis.call('GET', KEYS[3]) or '0') >= tonumber(ARGV[5]) then return 4 end
if session_tripped(KEYS[4], tonumber(ARGV[6]), tonumber(ARGV[7]), tonumber(ARGV[8])) then return 4 end
if account_tripped(KEYS[5], tonumber(ARGV[9]), tonumber(ARGV[7]), tonumber(ARGV[10]), tonumber(ARGV[11])) then return 4 end
local cur = redis.call('GET', KEYS[1])
if cur == ARGV[2] then return 1 end
if redis.call('EXISTS', KEYS[2]) == 1 then return 2 end
if cur ~= ARGV[1] then return 3 end
redis.call('SET', KEYS[1], ARGV[2], 'PX', ARGV[3])
redis.call('SET', KEYS[2], '1', 'PX', ARGV[4])
return 0
`)

// KEYS[1] account+model streak, KEYS[2] account results, KEYS[3]
// (optional) session results; ARGV[1] ttl ms, ARGV[2] entry, ARGV[3] session
// window size, ARGV[4] "f" or "s", ARGV[5] account window size (0 = the
// account results are not written).
var stickyMagnetRecordHealthScript = redis.NewScript(`
if ARGV[4] == 'f' then
  redis.call('INCR', KEYS[1])
  redis.call('PEXPIRE', KEYS[1], ARGV[1])
else
  redis.call('DEL', KEYS[1])
end
local account_size = tonumber(ARGV[5])
if account_size > 0 then
  redis.call('LPUSH', KEYS[2], ARGV[2])
  redis.call('LTRIM', KEYS[2], 0, account_size - 1)
  redis.call('PEXPIRE', KEYS[2], ARGV[1])
end
if #KEYS > 2 then
  redis.call('LPUSH', KEYS[3], ARGV[2])
  redis.call('LTRIM', KEYS[3], 0, tonumber(ARGV[3]) - 1)
  redis.call('PEXPIRE', KEYS[3], ARGV[1])
end
return 1
`)

func (s *anthropicStickyMagnetStore) CompareAndSetSticky(ctx context.Context, groupID int64, sessionHash string, old, newID int64, ttl time.Duration) (bool, error) {
	expected := ""
	if old > 0 {
		expected = fmt.Sprintf("%d", old)
	}
	n, err := stickyMagnetCompareAndSetScript.Run(ctx, s.rdb, []string{stickyMagnetBindingKey(groupID, sessionHash)}, expected, newID, ttlMillis(ttl)).Int()
	return n == 1, err
}

func (s *anthropicStickyMagnetStore) CompareAndExpireSticky(ctx context.Context, groupID int64, sessionHash string, value int64, ttl time.Duration) (bool, error) {
	n, err := stickyMagnetCompareAndExpireScript.Run(ctx, s.rdb, []string{stickyMagnetBindingKey(groupID, sessionHash)}, fmt.Sprintf("%d", value), ttlMillis(ttl)).Int()
	return n == 1, err
}

func (s *anthropicStickyMagnetStore) CompareAndDeleteSticky(ctx context.Context, groupID int64, sessionHash string, value int64) (bool, error) {
	n, err := stickyMagnetCompareAndDeleteScript.Run(ctx, s.rdb, []string{stickyMagnetBindingKey(groupID, sessionHash)}, fmt.Sprintf("%d", value)).Int()
	return n == 1, err
}

func (s *anthropicStickyMagnetStore) InReturnCooldown(ctx context.Context, groupID int64, sessionHash string) (bool, error) {
	n, err := s.rdb.Exists(ctx, stickyMagnetCooldownKey(groupID, sessionHash)).Result()
	return n > 0, err
}

func (s *anthropicStickyMagnetStore) MarkReturnObserved(ctx context.Context, groupID int64, sessionHash string, ttl time.Duration) (bool, error) {
	return s.rdb.SetNX(ctx, stickyMagnetObserveKey(groupID, sessionHash), "1", ttl).Result()
}

func (s *anthropicStickyMagnetStore) CommitReturn(ctx context.Context, groupID int64, sessionHash string, expectedOld, newID int64, stickyTTL, cooldown time.Duration, health service.StickyMagnetHealthCheck) (service.StickyMagnetCommitResult, error) {
	keys := []string{
		stickyMagnetBindingKey(groupID, sessionHash),
		stickyMagnetCooldownKey(groupID, sessionHash),
		stickyMagnetModelFailKey(newID, health.Model),
		stickyMagnetSessionResultsKey(groupID, sessionHash, newID),
		stickyMagnetAccountResultsKey(newID),
	}
	n, err := stickyMagnetCommitReturnScript.Run(ctx, s.rdb, keys,
		fmt.Sprintf("%d", expectedOld), fmt.Sprintf("%d", newID), ttlMillis(stickyTTL), ttlMillis(cooldown),
		health.ModelFailThreshold, health.SessionWindowSize, health.WindowStart.UnixMilli(), health.SessionFailMin,
		health.AccountWindowSize, health.AccountMinSamples, service.StickyMagnetAccountFailPercent).Int()
	if err != nil {
		return service.StickyMagnetCommitConflict, err
	}
	switch n {
	case 0:
		return service.StickyMagnetCommitOK, nil
	case 1:
		return service.StickyMagnetCommitAlready, nil
	case 2:
		return service.StickyMagnetCommitCooldown, nil
	case 4:
		return service.StickyMagnetCommitUnhealthy, nil
	default:
		return service.StickyMagnetCommitConflict, nil
	}
}

func (s *anthropicStickyMagnetStore) recordHealth(ctx context.Context, event service.StickyMagnetHealthEvent, kind string) error {
	keys := []string{stickyMagnetModelFailKey(event.AccountID, event.Model), stickyMagnetAccountResultsKey(event.AccountID)}
	if event.SessionHash != "" {
		keys = append(keys, stickyMagnetSessionResultsKey(event.GroupID, event.SessionHash, event.AccountID))
	}
	accountSize := event.AccountWindowSize
	if accountSize < 0 {
		accountSize = 0
	}
	entry := fmt.Sprintf("%s:%d", kind, event.At.UnixMilli())
	return stickyMagnetRecordHealthScript.Run(ctx, s.rdb, keys, ttlMillis(event.TTL), entry, event.WindowSize, kind, accountSize).Err()
}

func (s *anthropicStickyMagnetStore) RecordHealthFailure(ctx context.Context, event service.StickyMagnetHealthEvent) error {
	return s.recordHealth(ctx, event, "f")
}

func (s *anthropicStickyMagnetStore) RecordHealthSuccess(ctx context.Context, event service.StickyMagnetHealthEvent) error {
	return s.recordHealth(ctx, event, "s")
}

// ReadHealth pipelines, for every account, the streak (when model is set),
// the session list (when sessionHash is set) and the account list. The
// window is applied here.
func (s *anthropicStickyMagnetStore) ReadHealth(ctx context.Context, groupID int64, sessionHash, model string, accountIDs []int64, windowStart time.Time) (map[int64]service.StickyMagnetHealthCounts, error) {
	out := make(map[int64]service.StickyMagnetHealthCounts, len(accountIDs))
	if len(accountIDs) == 0 {
		return out, nil
	}
	pipe := s.rdb.Pipeline()
	streaks := make(map[int64]*redis.StringCmd, len(accountIDs))
	lists := make(map[int64]*redis.StringSliceCmd, len(accountIDs))
	accountLists := make(map[int64]*redis.StringSliceCmd, len(accountIDs))
	for _, id := range accountIDs {
		if model != "" {
			streaks[id] = pipe.Get(ctx, stickyMagnetModelFailKey(id, model))
		}
		if sessionHash != "" {
			lists[id] = pipe.LRange(ctx, stickyMagnetSessionResultsKey(groupID, sessionHash, id), 0, int64(service.StickyMagnetSessionWindowSize)-1)
		}
		accountLists[id] = pipe.LRange(ctx, stickyMagnetAccountResultsKey(id), 0, int64(service.StickyMagnetAccountWindowSize)-1)
	}
	if _, err := pipe.Exec(ctx); err != nil && err != redis.Nil {
		return nil, err
	}
	startMs := windowStart.UnixMilli()
	for _, id := range accountIDs {
		var c service.StickyMagnetHealthCounts
		if cmd := streaks[id]; cmd != nil {
			if n, err := cmd.Int(); err == nil {
				c.ModelFailures = n
			} else if err != redis.Nil {
				return nil, err
			}
		}
		var err error
		if c.SessionFailures, c.SessionSuccesses, err = countStickyMagnetResults(lists[id], startMs); err != nil {
			return nil, err
		}
		if c.AccountFailures, c.AccountSuccesses, err = countStickyMagnetResults(accountLists[id], startMs); err != nil {
			return nil, err
		}
		out[id] = c
	}
	return out, nil
}

// countStickyMagnetResults counts a results list read in a pipeline; a nil
// command (list not read) counts nothing.
func countStickyMagnetResults(cmd *redis.StringSliceCmd, startMs int64) (failures, successes int, err error) {
	if cmd == nil {
		return 0, 0, nil
	}
	items, err := cmd.Result()
	if err != nil && err != redis.Nil {
		return 0, 0, err
	}
	for _, it := range items {
		kind, ts, ok := parseStickyMagnetResult(it)
		if !ok || ts < startMs {
			continue
		}
		if kind == 'f' {
			failures++
		} else {
			successes++
		}
	}
	return failures, successes, nil
}

func parseStickyMagnetResult(item string) (byte, int64, bool) {
	if len(item) < 3 || item[1] != ':' {
		return 0, 0, false
	}
	ts, err := strconv.ParseInt(item[2:], 10, 64)
	if err != nil {
		return 0, 0, false
	}
	return item[0], ts, true
}

func (s *anthropicStickyMagnetStore) MarkLogOnce(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	return s.rdb.SetNX(ctx, key, "1", ttl).Result()
}
