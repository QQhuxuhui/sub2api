package repository

import (
	"context"
	"errors"
	"strconv"

	"github.com/redis/go-redis/v9"
)

var compareAndDeleteStickySessionScript = redis.NewScript(`
if redis.call('GET', KEYS[1]) ~= ARGV[1] then return 0 end
redis.call('DEL', KEYS[1])
return 1
`)

// CompareAndDeleteSessionAccountID 仅当会话仍绑定 accountID 时删除（service.StickySessionCompareDeleter）。
func (c *gatewayCache) CompareAndDeleteSessionAccountID(ctx context.Context, groupID int64, sessionHash string, accountID int64) (bool, error) {
	if c == nil || c.rdb == nil {
		return false, errors.New("gateway cache unavailable")
	}
	n, err := compareAndDeleteStickySessionScript.Run(ctx, c.rdb,
		[]string{buildSessionKey(groupID, sessionHash)}, strconv.FormatInt(accountID, 10)).Int()
	return n == 1, err
}
