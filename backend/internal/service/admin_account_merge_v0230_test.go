//go:build unit

package service

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

// 合并上游 v0.2.30 时 admin_account 的两处修复：
//  1. UpdateAccountExtra 原先只在改长上下文计费键时才跑共同校验，现在只改
//     openai_strip_cache_creation 或 openai_cache_simulation 也要校验；
//  2. 上游新增的「清 video opt-in 缓存」AfterAccountCommit 必须注册在可能提前 return 的
//     restoreKeepAvailableAccountState 之前——同一次更新同时打开 keep_available 与视频设置时也不能漏。

func TestAdminServiceUpdateAccountExtraValidatesCacheSwitchesAlone(t *testing.T) {
	for name, updates := range map[string]map[string]any{
		"strip cache creation not a bool":   {openAIStripCacheCreationKey: "true"},
		"cache simulation not an object":    {openAICacheSimulationKey: "on"},
		"cache simulation with bad range":   {openAICacheSimulationKey: map[string]any{"enabled": true, "lo": 90, "hi": 10}},
		"cache simulation enabled not bool": {openAICacheSimulationKey: map[string]any{"enabled": "yes"}},
	} {
		t.Run(name, func(t *testing.T) {
			repo := &longContextBillingRepoStub{account: &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}}
			svc := &adminServiceImpl{accountRepo: repo}

			err := svc.UpdateAccountExtra(context.Background(), 1, updates)

			require.Error(t, err)
			require.Equal(t, http.StatusBadRequest, infraerrors.Code(err))
			require.Zero(t, repo.updateExtraCalls, "an invalid value must not be written")
		})
	}
}

func TestAdminServiceUpdateAccountExtraAcceptsValidCacheSwitchesAlone(t *testing.T) {
	for name, updates := range map[string]map[string]any{
		"strip cache creation off": {openAIStripCacheCreationKey: false},
		"cache simulation object":  {openAICacheSimulationKey: map[string]any{"enabled": true, "lo": 10, "hi": 90}},
	} {
		t.Run(name, func(t *testing.T) {
			repo := &longContextBillingRepoStub{account: &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}}
			svc := &adminServiceImpl{accountRepo: repo}

			require.NoError(t, svc.UpdateAccountExtra(context.Background(), 1, updates))
			require.Equal(t, 1, repo.updateExtraCalls)
		})
	}
}

// videoOptInBlocker 是 adminServiceImpl.runtimeBlocker：记录 video opt-in 缓存失效次数。
type videoOptInBlocker struct {
	invalidations int
	cleared       []int64
}

func (b *videoOptInBlocker) BlockAccountScheduling(*Account, time.Time, string) {}
func (b *videoOptInBlocker) ClearAccountSchedulingBlock(id int64)               { b.cleared = append(b.cleared, id) }
func (b *videoOptInBlocker) InvalidateVideoOptInCache()                         { b.invalidations++ }

// keepAvailableVideoRepo 在 longContextBillingRepoStub 上加 keep_available 恢复：
// UpdateExtra 把改动合并进账号，恢复可按需失败。
type keepAvailableVideoRepo struct {
	longContextBillingRepoStub
	restoreErr   error
	restoreCalls int
}

func (r *keepAvailableVideoRepo) UpdateExtra(_ context.Context, _ int64, updates map[string]any) error {
	r.updateExtraCalls++
	if r.account.Extra == nil {
		r.account.Extra = map[string]any{}
	}
	for k, v := range updates {
		r.account.Extra[k] = v
	}
	return nil
}

func (r *keepAvailableVideoRepo) RestoreKeepAvailableState(context.Context, int64) (bool, error) {
	r.restoreCalls++
	return r.restoreErr == nil, r.restoreErr
}

func keepAvailableVideoUpdates() map[string]any {
	return map[string]any{KeepAvailableExtraKey: true, CodexVideoReadBridgeExtraKey: true}
}

func newKeepAvailableVideoRepo(restoreErr error) *keepAvailableVideoRepo {
	repo := &keepAvailableVideoRepo{restoreErr: restoreErr}
	repo.account = &Account{
		ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true,
		Credentials: map[string]any{"access_token": "tok", "chatgpt_account_id": "acct_1"},
		Extra:       map[string]any{},
	}
	return repo
}

func TestAdminServiceUpdateAccountExtraKeepAvailableWithVideoInvalidatesOptInCache(t *testing.T) {
	for name, restoreErr := range map[string]error{
		"restore succeeds": nil,
		"restore fails":    errors.New("restore failed"),
	} {
		t.Run(name, func(t *testing.T) {
			repo := newKeepAvailableVideoRepo(restoreErr)
			blocker := &videoOptInBlocker{}
			svc := &adminServiceImpl{accountRepo: repo, runtimeBlocker: blocker}

			err := svc.UpdateAccountExtra(context.Background(), 1, keepAvailableVideoUpdates())

			if restoreErr != nil {
				require.ErrorIs(t, err, restoreErr)
			} else {
				require.NoError(t, err)
				require.Equal(t, []int64{1}, blocker.cleared)
			}
			require.Equal(t, 1, repo.updateExtraCalls)
			require.Equal(t, 1, repo.restoreCalls, "keep_available=true runs the restoration")
			require.Equal(t, 1, blocker.invalidations, "the video opt-in cache is invalidated even when restoration returns early")
		})
	}
}

func TestAdminServiceUpdateAccountKeepAvailableWithVideoInvalidatesOptInCache(t *testing.T) {
	for name, restoreErr := range map[string]error{
		"restore succeeds": nil,
		"restore fails":    errors.New("restore failed"),
	} {
		t.Run(name, func(t *testing.T) {
			repo := newKeepAvailableVideoRepo(restoreErr)
			blocker := &videoOptInBlocker{}
			svc := &adminServiceImpl{accountRepo: repo, runtimeBlocker: blocker}

			updated, err := svc.UpdateAccount(context.Background(), 1, &UpdateAccountInput{Extra: keepAvailableVideoUpdates()})

			if restoreErr != nil {
				require.ErrorIs(t, err, restoreErr)
				require.Nil(t, updated)
			} else {
				require.NoError(t, err)
				require.True(t, updated.KeepAvailable())
				require.Equal(t, true, updated.Extra[CodexVideoReadBridgeExtraKey])
			}
			require.Equal(t, 1, repo.restoreCalls, "keep_available=true runs the restoration")
			require.Equal(t, 1, blocker.invalidations, "the video opt-in cache is invalidated even when restoration returns early")
		})
	}
}
