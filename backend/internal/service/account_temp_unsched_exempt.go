package service

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// 账号「永不临时下线」开关。
//
// 开关打开(extra.temp_unschedulable_exempt=true)后，任何路径请求的临时下线
// (SetTempUnschedulable：池模式同号重试耗尽、传输错误、自定义临时下线规则、
// 鉴权类冷却等)都不写库，账号始终保持可调度。429 限流 / 529 过载窗口不受影响。
//
// 为避免故障中的账号每次都排在最前面先失败一轮，被豁免的下线请求会在本进程内
// 记一个同样时长的「降权」：降权期内该账号在 Anthropic/Gemini 调度候选里排到
// 最低优先级(其它账号都不可用时仍会被选中)，到期自动恢复，不写库、不显示状态。

// AccountExtraTempUnschedulableExempt 是账号 extra 中的开关键。
const AccountExtraTempUnschedulableExempt = "temp_unschedulable_exempt"

// tempUnschedExemptDemotedPriority 降权期账号在调度排序中使用的优先级
// (只改调度用的副本，不改库)。优先级只参与比较，不参与数值计算。
const tempUnschedExemptDemotedPriority = 1 << 30

// IsTempUnschedulableExempt 报告账号是否打开了「永不临时下线」开关。
func (a *Account) IsTempUnschedulableExempt() bool {
	if a == nil {
		return false
	}
	return resolveAccountExtraBool(a.Extra, AccountExtraTempUnschedulableExempt)
}

type tempUnschedExemptDemotions struct {
	mu    sync.Mutex
	until map[int64]time.Time
}

var accountTempUnschedDemotions = &tempUnschedExemptDemotions{until: make(map[int64]time.Time)}

// NoteTempUnschedulableRequest 记录一次临时下线请求(由仓库层在写库前调用)。
// 对未豁免的账号它没有作用：这些账号随后会被写成临时不可调度，本身就不在候选里。
func NoteTempUnschedulableRequest(accountID int64, until time.Time) {
	if accountID <= 0 || !until.After(time.Now()) {
		return
	}
	d := accountTempUnschedDemotions
	d.mu.Lock()
	defer d.mu.Unlock()
	if cur, ok := d.until[accountID]; !ok || until.After(cur) {
		d.until[accountID] = until
	}
}

func (d *tempUnschedExemptDemotions) active(accountID int64, now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	until, ok := d.until[accountID]
	if !ok {
		return false
	}
	if !now.Before(until) {
		delete(d.until, accountID)
		return false
	}
	return true
}

// demoteTempUnschedExemptAccounts 把降权期内的豁免账号排到最低优先级。
// 调度列表可能来自快照缓存，所以有改动时先复制切片，不改原数组。
func demoteTempUnschedExemptAccounts(ctx context.Context, accounts []Account) []Account {
	if len(accounts) == 0 {
		return accounts
	}
	now := time.Now()
	var out []Account
	for i := range accounts {
		acc := &accounts[i]
		if !acc.IsTempUnschedulableExempt() || !accountTempUnschedDemotions.active(acc.ID, now) {
			continue
		}
		if out == nil {
			out = make([]Account, len(accounts))
			copy(out, accounts)
		}
		out[i].Priority = tempUnschedExemptDemotedPriority
		slog.DebugContext(ctx, "account_temp_unsched_exempt_demoted", "account_id", acc.ID)
	}
	if out == nil {
		return accounts
	}
	return out
}

// listSchedulableAccounts 是调度候选列表的挂点：在上游实现结果上做豁免账号降权。
func (s *GatewayService) listSchedulableAccounts(ctx context.Context, groupID *int64, platform string, hasForcePlatform bool) ([]Account, bool, error) {
	accounts, useMixed, err := s.listSchedulableAccountsBase(ctx, groupID, platform, hasForcePlatform)
	if err != nil {
		return accounts, useMixed, err
	}
	return demoteTempUnschedExemptAccounts(ctx, accounts), useMixed, nil
}
