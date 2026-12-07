//go:build unit

package repository

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestUserRepositoryCreateDefaultsUserTypeToNormal(t *testing.T) {
	repo, _ := newUserEntRepo(t)
	ctx := context.Background()

	u := &service.User{Email: "plain@example.com", PasswordHash: "hash", Role: service.RoleUser, Status: service.StatusActive}
	require.NoError(t, repo.Create(ctx, u))
	// 创建后回填持久化值：首次响应与随后 /auth/me 一致。
	require.Equal(t, service.UserTypeNormal, u.UserType)

	got, err := repo.GetByID(ctx, u.ID)
	require.NoError(t, err)
	require.Equal(t, service.UserTypeNormal, got.UserType)
}

func TestUserRepositoryUserTypeUpdateMaskAndListFilter(t *testing.T) {
	repo, _ := newUserEntRepo(t)
	ctx := context.Background()

	ent := &service.User{Email: "ent@example.com", PasswordHash: "hash", Role: service.RoleUser, Status: service.StatusActive, UserType: service.UserTypeEnterprise}
	require.NoError(t, repo.Create(ctx, ent))
	require.Equal(t, service.UserTypeEnterprise, ent.UserType)
	plain := &service.User{Email: "plain@example.com", PasswordHash: "hash", Role: service.RoleUser, Status: service.StatusActive}
	require.NoError(t, repo.Create(ctx, plain))

	// 掩码未声明 UserType 时不写回。
	snapshot, err := repo.GetByID(ctx, plain.ID)
	require.NoError(t, err)
	snapshot.UserType = service.UserTypeEnterprise
	snapshot.Username = "renamed"
	require.NoError(t, repo.Update(ctx, snapshot, service.UserUpdateFields{Username: true}))
	got, err := repo.GetByID(ctx, plain.ID)
	require.NoError(t, err)
	require.Equal(t, service.UserTypeNormal, got.UserType)

	noSubs := false
	params := pagination.PaginationParams{Page: 1, PageSize: 20}
	list, _, err := repo.ListWithFilters(ctx, params, service.UserListFilters{UserType: service.UserTypeEnterprise, IncludeSubscriptions: &noSubs})
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, ent.ID, list[0].ID)
	require.Equal(t, service.UserTypeEnterprise, list[0].UserType)

	// 声明 UserType 后写回。
	snapshot.UserType = service.UserTypeEnterprise
	require.NoError(t, repo.Update(ctx, snapshot, service.UserUpdateFields{UserType: true}))
	list, _, err = repo.ListWithFilters(ctx, params, service.UserListFilters{UserType: service.UserTypeEnterprise, IncludeSubscriptions: &noSubs})
	require.NoError(t, err)
	require.Len(t, list, 2)

	list, _, err = repo.ListWithFilters(ctx, params, service.UserListFilters{UserType: service.UserTypeNormal, IncludeSubscriptions: &noSubs})
	require.NoError(t, err)
	require.Empty(t, list)
}
