//go:build unit

package service

import (
	"context"
	"net/http"
	"testing"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

type userTypeRepoStub struct {
	*userRepoStub
	lastFields  *UserUpdateFields
	updateCalls int
}

func (s *userTypeRepoStub) Update(_ context.Context, user *User, fields UserUpdateFields) error {
	s.updateCalls++
	f := fields
	s.lastFields = &f
	clone := *user
	s.userRepoStub.user = &clone
	return nil
}

func TestAdminService_CreateUser_UserTypeDefaultsToNormal(t *testing.T) {
	repo := &userRepoStub{nextID: 50}
	svc := &adminServiceImpl{userRepo: repo}

	user, err := svc.CreateUser(context.Background(), &CreateUserInput{Email: "n@test.com", Password: "strong-pass"})
	require.NoError(t, err)
	require.Equal(t, UserTypeNormal, user.UserType)
	require.Len(t, repo.created, 1)
	require.Equal(t, UserTypeNormal, repo.created[0].UserType)
}

func TestAdminService_CreateUser_EnterpriseUserType(t *testing.T) {
	repo := &userRepoStub{nextID: 51}
	svc := &adminServiceImpl{userRepo: repo}

	user, err := svc.CreateUser(context.Background(), &CreateUserInput{Email: "e@test.com", Password: "strong-pass", UserType: UserTypeEnterprise})
	require.NoError(t, err)
	require.Equal(t, UserTypeEnterprise, user.UserType)
}

func TestAdminService_CreateUser_InvalidUserTypeRejected(t *testing.T) {
	repo := &userRepoStub{nextID: 52}
	svc := &adminServiceImpl{userRepo: repo}

	_, err := svc.CreateUser(context.Background(), &CreateUserInput{Email: "x@test.com", Password: "strong-pass", UserType: "vip"})
	require.Error(t, err)
	require.Equal(t, http.StatusBadRequest, infraerrors.Code(err))
	require.Empty(t, repo.created)
}

func TestAdminService_UpdateUser_UserType(t *testing.T) {
	t.Run("nil keeps existing", func(t *testing.T) {
		repo := &userTypeRepoStub{userRepoStub: &userRepoStub{user: &User{ID: 7, Email: "u@x.com", Role: RoleUser, UserType: UserTypeEnterprise}}}
		svc := &adminServiceImpl{userRepo: repo, redeemCodeRepo: &redeemRepoStub{}}
		name := "n"
		updated, err := svc.UpdateUser(context.Background(), 7, &UpdateUserInput{Username: &name})
		require.NoError(t, err)
		require.Equal(t, UserTypeEnterprise, updated.UserType)
		require.False(t, repo.lastFields.UserType)
	})
	t.Run("change writes column", func(t *testing.T) {
		repo := &userTypeRepoStub{userRepoStub: &userRepoStub{user: &User{ID: 7, Email: "u@x.com", Role: RoleUser, UserType: UserTypeNormal}}}
		svc := &adminServiceImpl{userRepo: repo, redeemCodeRepo: &redeemRepoStub{}}
		ut := UserTypeEnterprise
		updated, err := svc.UpdateUser(context.Background(), 7, &UpdateUserInput{UserType: &ut})
		require.NoError(t, err)
		require.Equal(t, UserTypeEnterprise, updated.UserType)
		require.True(t, repo.lastFields.UserType)
	})
	t.Run("unchanged value not written", func(t *testing.T) {
		repo := &userTypeRepoStub{userRepoStub: &userRepoStub{user: &User{ID: 7, Email: "u@x.com", Role: RoleUser, UserType: UserTypeNormal}}}
		svc := &adminServiceImpl{userRepo: repo, redeemCodeRepo: &redeemRepoStub{}}
		ut := UserTypeNormal
		_, err := svc.UpdateUser(context.Background(), 7, &UpdateUserInput{UserType: &ut})
		require.NoError(t, err)
		require.False(t, repo.lastFields.UserType)
	})
	t.Run("invalid rejected before write", func(t *testing.T) {
		repo := &userTypeRepoStub{userRepoStub: &userRepoStub{user: &User{ID: 7, Email: "u@x.com", Role: RoleUser, UserType: UserTypeNormal}}}
		svc := &adminServiceImpl{userRepo: repo, redeemCodeRepo: &redeemRepoStub{}}
		for _, bad := range []string{"", "admin", "Enterprise"} {
			ut := bad
			_, err := svc.UpdateUser(context.Background(), 7, &UpdateUserInput{UserType: &ut})
			require.Error(t, err, bad)
			require.Equal(t, http.StatusBadRequest, infraerrors.Code(err))
		}
		require.Zero(t, repo.updateCalls)
	})
}
