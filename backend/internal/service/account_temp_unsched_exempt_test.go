//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func resetTempUnschedDemotionsForTest(t *testing.T) {
	t.Helper()
	accountTempUnschedDemotions.mu.Lock()
	accountTempUnschedDemotions.until = make(map[int64]time.Time)
	accountTempUnschedDemotions.mu.Unlock()
	t.Cleanup(func() {
		accountTempUnschedDemotions.mu.Lock()
		accountTempUnschedDemotions.until = make(map[int64]time.Time)
		accountTempUnschedDemotions.mu.Unlock()
	})
}

func TestAccountIsTempUnschedulableExempt(t *testing.T) {
	require.False(t, (*Account)(nil).IsTempUnschedulableExempt())
	require.False(t, (&Account{}).IsTempUnschedulableExempt())
	require.False(t, (&Account{Extra: map[string]any{AccountExtraTempUnschedulableExempt: false}}).IsTempUnschedulableExempt())
	require.True(t, (&Account{Extra: map[string]any{AccountExtraTempUnschedulableExempt: true}}).IsTempUnschedulableExempt())
	require.True(t, (&Account{Extra: map[string]any{AccountExtraTempUnschedulableExempt: "true"}}).IsTempUnschedulableExempt())
}

func TestDemoteTempUnschedExemptAccounts(t *testing.T) {
	resetTempUnschedDemotionsForTest(t)
	exempt := map[string]any{AccountExtraTempUnschedulableExempt: true}
	accounts := []Account{
		{ID: 1, Priority: 1, Extra: exempt},
		{ID: 2, Priority: 1},
		{ID: 3, Priority: 1, Extra: exempt},
	}

	// 没有下线请求：原样返回同一切片。
	got := demoteTempUnschedExemptAccounts(context.Background(), accounts)
	require.Same(t, &accounts[0], &got[0])

	// 账号 1(豁免)和 2(未豁免)都被请求下线；只有豁免账号降权，且不改原切片。
	NoteTempUnschedulableRequest(1, time.Now().Add(time.Minute))
	NoteTempUnschedulableRequest(2, time.Now().Add(time.Minute))
	got = demoteTempUnschedExemptAccounts(context.Background(), accounts)
	require.Equal(t, tempUnschedExemptDemotedPriority, got[0].Priority)
	require.Equal(t, 1, got[1].Priority)
	require.Equal(t, 1, got[2].Priority)
	require.Equal(t, 1, accounts[0].Priority, "快照切片不能被改")

	// 更短的下线请求不会缩短降权期；过期后自动恢复。
	NoteTempUnschedulableRequest(3, time.Now().Add(-time.Second))
	require.False(t, accountTempUnschedDemotions.active(3, time.Now()))
	accountTempUnschedDemotions.mu.Lock()
	accountTempUnschedDemotions.until[1] = time.Now().Add(-time.Millisecond)
	accountTempUnschedDemotions.mu.Unlock()
	got = demoteTempUnschedExemptAccounts(context.Background(), accounts)
	require.Equal(t, 1, got[0].Priority)
}

func TestNoteTempUnschedulableRequestKeepsLongest(t *testing.T) {
	resetTempUnschedDemotionsForTest(t)
	long := time.Now().Add(10 * time.Minute)
	NoteTempUnschedulableRequest(7, long)
	NoteTempUnschedulableRequest(7, time.Now().Add(time.Minute))
	accountTempUnschedDemotions.mu.Lock()
	defer accountTempUnschedDemotions.mu.Unlock()
	require.True(t, accountTempUnschedDemotions.until[7].Equal(long))
}
