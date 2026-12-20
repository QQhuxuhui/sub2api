package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
)

// Gemini 原生 Interactions API 透传：网关不改写会话内容，只负责把续接请求固定到创建会话的账号。
// 上游（如 aistudio2api）把会话历史存在各自实例里，跨实例查不到，所以续接必须硬绑定账号。

// GeminiInteractionsCredentialKey 是 API Key 账号凭据里声明「上游支持 /v1beta/interactions」的布尔键。
// 调度快照投影须保留它，候选过滤才能直接判定（repository/scheduler_cache.go）。
const GeminiInteractionsCredentialKey = "gemini_interactions_enabled"

// GeminiInteractionBindingTTL 是会话→账号绑定的保留时长。
const GeminiInteractionBindingTTL = 7 * 24 * time.Hour

// geminiInteractionIDMaxLen 是会话 id 的最大长度（入口与上游返回共用同一规则）。
const geminiInteractionIDMaxLen = 512

var (
	// ErrGeminiInteractionBindingNotFound 表示绑定不存在（未创建、已过期或 store=false）。
	ErrGeminiInteractionBindingNotFound = errors.New("gemini interaction binding not found")
	// ErrGeminiInteractionBindingConflict 表示同一 id 已绑定到其他用户或账号；原绑定保留。
	ErrGeminiInteractionBindingConflict = errors.New("gemini interaction binding conflict")
)

// GeminiInteractionBinding 记录会话由哪个用户在哪个账号上创建。
type GeminiInteractionBinding struct {
	AccountID int64 `json:"account_id"`
	UserID    int64 `json:"user_id"`
	GroupID   int64 `json:"group_id"`
}

// GeminiInteractionBindingCache 存储会话→账号绑定。
type GeminiInteractionBindingCache interface {
	// Get 不存在时返回 ErrGeminiInteractionBindingNotFound。
	Get(ctx context.Context, interactionID string) (*GeminiInteractionBinding, error)
	// Set 原子条件写入：不存在则写；已存在且用户、账号都相同则刷新 TTL；
	// 否则返回 ErrGeminiInteractionBindingConflict 并保留原绑定。
	Set(ctx context.Context, interactionID string, binding GeminiInteractionBinding, ttl time.Duration) error
}

// IsGeminiInteractionsAccount 判断账号是否声明支持 Interactions：仅 Gemini API Key 账号。
func IsGeminiInteractionsAccount(account *Account) bool {
	if account == nil || account.Platform != PlatformGemini || account.Type != AccountTypeAPIKey || account.Credentials == nil {
		return false
	}
	if strings.TrimSpace(account.GetCredential("api_key")) == "" {
		return false
	}
	enabled, _ := account.Credentials[GeminiInteractionsCredentialKey].(bool)
	return enabled
}

// ValidGeminiInteractionID 校验会话 id：1..512 个可打印 ASCII，不含会影响路径或引号的字符。
func ValidGeminiInteractionID(id string) bool {
	if id == "" || len(id) > geminiInteractionIDMaxLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		ch := id[i]
		if ch < 0x21 || ch > 0x7e {
			return false
		}
		switch ch {
		case '/', '?', '#', '%', '\\', '"', '\'':
			return false
		}
	}
	return true
}

// GeminiInteractionBindPersistError 表示绑定写入失败且响应尚未提交：handler 写 503，不换号、不重放、不计费。
type GeminiInteractionBindPersistError struct {
	InteractionID string
	Err           error
}

func (e *GeminiInteractionBindPersistError) Error() string {
	return "gemini interaction binding persist failed: " + e.Err.Error()
}

func (e *GeminiInteractionBindPersistError) Unwrap() error { return e.Err }

// GeminiInteractionUnknownOutcomeError 表示请求可能已在上游创建会话但结果未知：
// 转发层已写出 5xx，handler 不换号、不重放、不计费。
type GeminiInteractionUnknownOutcomeError struct {
	Reason string
}

func (e *GeminiInteractionUnknownOutcomeError) Error() string {
	return "gemini interaction outcome unknown: " + e.Reason
}

// GeminiInteractionsGroupSupported 判断分组内是否存在开启 Interactions 的 active 账号（不看限流/临时不可调度）。
func (s *GatewayService) GeminiInteractionsGroupSupported(ctx context.Context, groupID *int64) (bool, error) {
	if groupID == nil || s.accountRepo == nil {
		return false, nil
	}
	accounts, err := s.accountRepo.ListByGroup(ctx, *groupID)
	if err != nil {
		return false, err
	}
	for i := range accounts {
		if IsGeminiInteractionsAccount(&accounts[i]) {
			return true, nil
		}
	}
	return false, nil
}

// GeminiInteractionBoundAccount 读取绑定账号并判断它是否仍属于当前分组。
// 账号不存在（含已删除）或不在分组内时 inGroup=false。
func (s *GatewayService) GeminiInteractionBoundAccount(ctx context.Context, groupID *int64, accountID int64) (*Account, bool, error) {
	if groupID == nil || s.accountRepo == nil || accountID <= 0 {
		return nil, false, nil
	}
	account, err := s.accountRepo.GetByID(ctx, accountID)
	if err != nil {
		if errors.Is(err, ErrAccountNotFound) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if account == nil || !slices.Contains(account.GroupIDs, *groupID) {
		return nil, false, nil
	}
	return account, true, nil
}

// GeminiInteractionsExclusions 返回选号排除集：未开启 Interactions 的候选账号一律排除；
// boundAccountID > 0 时只保留绑定账号。
func (s *GatewayService) GeminiInteractionsExclusions(ctx context.Context, groupID *int64, boundAccountID int64) (map[int64]struct{}, error) {
	accounts, _, err := s.listSchedulableAccounts(ctx, groupID, PlatformGemini, false)
	if err != nil {
		return nil, err
	}
	excluded := make(map[int64]struct{}, len(accounts))
	for i := range accounts {
		account := &accounts[i]
		keep := IsGeminiInteractionsAccount(account)
		if boundAccountID > 0 {
			keep = account.ID == boundAccountID
		}
		if !keep {
			excluded[account.ID] = struct{}{}
		}
	}
	return excluded, nil
}
