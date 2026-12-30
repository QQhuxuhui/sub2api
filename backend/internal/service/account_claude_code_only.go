package service

import (
	"context"
	"errors"
	"log/slog"
)

// 账号「仅限 Claude Code 客户端」开关：选号时非 Claude Code 请求直接跳过该账号。
// 新逻辑集中在本文件，上游文件只加挂点。

// AccountExtraClaudeCodeOnly 是开关在 accounts.extra 里的键。
// 必须在调度快照白名单（repository.filterSchedulerExtra）内，否则选号读不到。
const AccountExtraClaudeCodeOnly = "claude_code_only"

// selectionFailureClientRestricted 是选号失败诊断类别，不得归入模型限流（否则会误报 429）。
const selectionFailureClientRestricted = "client_restricted"

// IsClaudeCodeOnly 只对 Anthropic 平台账号生效，其他平台忽略该键。
func (a *Account) IsClaudeCodeOnly() bool {
	return a != nil && a.Platform == PlatformAnthropic && resolveAccountExtraBool(a.Extra, AccountExtraClaudeCodeOnly)
}

// claudeCodeOnlyBlocks 判断该账号是否因客户端限制不能接当前请求。
// 没有客户端标识的入口（OpenAI 格式等）视为非 Claude Code。
func claudeCodeOnlyBlocks(ctx context.Context, account *Account) bool {
	return account.IsClaudeCodeOnly() && !IsClaudeCodeClient(ctx)
}

// StickySessionCompareDeleter 是 GatewayCache 的可选能力：绑定仍是 accountID 时才删除。
type StickySessionCompareDeleter interface {
	CompareAndDeleteSessionAccountID(ctx context.Context, groupID int64, sessionHash string, accountID int64) (bool, error)
}

// CompareAndDeleteSessionAccountID 透传到内层缓存：受限账号对本请求不可用，不受优先回流的绑定保护。
func (c *stickyMagnetGatewayCache) CompareAndDeleteSessionAccountID(ctx context.Context, groupID int64, sessionHash string, accountID int64) (bool, error) {
	return compareAndDeleteStickySession(ctx, c.GatewayCache, groupID, sessionHash, accountID)
}

func compareAndDeleteStickySession(ctx context.Context, cache GatewayCache, groupID int64, sessionHash string, accountID int64) (bool, error) {
	if deleter, ok := cache.(StickySessionCompareDeleter); ok {
		return deleter.CompareAndDeleteSessionAccountID(ctx, groupID, sessionHash, accountID)
	}
	current, err := cache.GetSessionAccountID(ctx, groupID, sessionHash)
	if err != nil {
		if errors.Is(err, ErrStickySessionNotFound) {
			return false, nil
		}
		return false, err
	}
	if current != accountID {
		return false, nil
	}
	return true, cache.DeleteSessionAccountID(ctx, groupID, sessionHash)
}

// dropClaudeCodeOnlyBinding 在会话绑定的账号因客户端限制不能接当前请求时清掉绑定并返回 0，
// 之后按新会话绑定到实际接单的账号；否则原样返回 boundAccountID。
func (s *GatewayService) dropClaudeCodeOnlyBinding(ctx context.Context, groupID *int64, sessionHash string, boundAccountID int64, account *Account) int64 {
	if boundAccountID <= 0 || !claudeCodeOnlyBlocks(ctx, account) {
		return boundAccountID
	}
	if sessionHash != "" && s.cache != nil {
		if _, err := compareAndDeleteStickySession(ctx, s.cache, derefGroupID(groupID), sessionHash, boundAccountID); err != nil {
			slog.Warn("account.claude_code_only_unbind_failed", "group_id", derefGroupID(groupID), "account_id", boundAccountID, "error", err)
		}
	}
	return 0
}

// DropClaudeCodeOnlySessionBinding 供 handler 在读出会话绑定后调用。
// 只在 Anthropic 平台、已有绑定且非 Claude Code 请求时才读取账号；读不到时不改绑定。
func (s *GatewayService) DropClaudeCodeOnlySessionBinding(ctx context.Context, platform string, groupID *int64, sessionHash string, boundAccountID int64) int64 {
	if s == nil || boundAccountID <= 0 || platform != PlatformAnthropic || IsClaudeCodeClient(ctx) {
		return boundAccountID
	}
	var (
		account *Account
		err     error
	)
	// 不走 getSchedulableAccount：它的阈值检查可能改动账号的调度状态。
	switch {
	case s.schedulerSnapshot != nil:
		account, err = s.schedulerSnapshot.GetAccount(ctx, boundAccountID)
	case s.accountRepo != nil:
		account, err = s.accountRepo.GetByID(ctx, boundAccountID)
	}
	if err != nil || account == nil {
		return boundAccountID
	}
	return s.dropClaudeCodeOnlyBinding(ctx, groupID, sessionHash, boundAccountID, account)
}
