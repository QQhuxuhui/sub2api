package service

import "context"

// SubmitBalanceCheckAfterDeduction 把余额告警检查交给有界通知工作池异步执行。
//
// 上游 v0.2.25 起 dispatchBalanceLowEmail 在调用线程同步发 SMTP（普通扣费路径本身已在
// 通知工作池里调用）。余额延迟扣减的结算器（UserBalanceSettler）逐个用户串行结算，若在结算
// 循环里同步发信，一个慢邮件服务器就会拖住其余用户的结算，所以走同一个工作池。队列满时
// 与普通扣费路径一样丢弃本次通知并记录。
func (s *BalanceNotifyService) SubmitBalanceCheckAfterDeduction(user *User, oldBalance, cost float64) bool {
	if s == nil || !s.canNotifyBalance(user) {
		return false
	}
	return s.usageNotifications.submit(func(ctx context.Context) {
		s.CheckBalanceAfterDeduction(ctx, user, oldBalance, cost)
	})
}
