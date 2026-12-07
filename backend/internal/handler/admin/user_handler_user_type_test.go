//go:build unit

package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAdminUserList_UserTypeFilter(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		query    string
		wantCode int
		want     string
	}{
		{"", http.StatusOK, ""},
		{"?user_type=normal", http.StatusOK, "normal"},
		{"?user_type=enterprise", http.StatusOK, "enterprise"},
		{"?user_type=vip", http.StatusBadRequest, ""},
		{"?user_type=Enterprise", http.StatusBadRequest, ""},
	} {
		t.Run(tc.query, func(t *testing.T) {
			stub := &listUsersFilterStub{AdminService: newStubAdminService()}
			r := gin.New()
			h := NewUserHandler(stub, nil, nil, nil, nil, nil, nil, nil, nil)
			r.GET("/admin/users", h.List)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/admin/users"+tc.query, nil))
			require.Equal(t, tc.wantCode, w.Code, w.Body.String())
			require.Equal(t, tc.want, stub.captured.UserType)
		})
	}
}

type userTypeCaptureService struct {
	service.AdminService
	create *service.CreateUserInput
	update *service.UpdateUserInput
}

func (s *userTypeCaptureService) CreateUser(_ context.Context, in *service.CreateUserInput) (*service.User, error) {
	s.create = in
	if in.UserType != "" && !service.ValidUserType(in.UserType) {
		return nil, service.ErrInvalidUserType
	}
	ut := in.UserType
	if ut == "" {
		ut = service.UserTypeNormal
	}
	return &service.User{ID: 1, Email: in.Email, UserType: ut}, nil
}

func (s *userTypeCaptureService) UpdateUser(_ context.Context, id int64, in *service.UpdateUserInput) (*service.User, error) {
	s.update = in
	return &service.User{ID: id, UserType: service.UserTypeEnterprise}, nil
}

func TestAdminUserCreateAndUpdatePassUserType(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := &userTypeCaptureService{}
	h := NewUserHandler(svc, nil, nil, nil, nil, nil, nil, nil, nil)
	r := gin.New()
	r.POST("/admin/users", h.Create)
	r.PUT("/admin/users/:id", h.Update)

	do := func(method, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		return w
	}

	w := do(http.MethodPost, "/admin/users", `{"email":"a@example.com","password":"secret12"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, "", svc.create.UserType)
	require.Contains(t, w.Body.String(), `"user_type":"normal"`)

	w = do(http.MethodPost, "/admin/users", `{"email":"a@example.com","password":"secret12","user_type":"vip"}`)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	w = do(http.MethodPut, "/admin/users/5", `{"username":"x"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Nil(t, svc.update.UserType)

	w = do(http.MethodPut, "/admin/users/5", `{"user_type":"enterprise"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NotNil(t, svc.update.UserType)
	require.Equal(t, "enterprise", *svc.update.UserType)
	require.Contains(t, w.Body.String(), `"user_type":"enterprise"`)
}

func TestRestrictedAdminKeyProjectsUserTypeOnlyWithUsersRead(t *testing.T) {
	gin.SetMode(gin.TestMode)
	user := &service.User{ID: 7, Email: "u@example.com", UserType: service.UserTypeEnterprise}
	for _, tc := range []struct {
		perms []string
		want  bool
	}{
		{[]string{"users.read"}, true},
		{[]string{"users.balance.read"}, false},
		{[]string{"groups.read"}, false},
	} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		c.Request = req.WithContext(adminaccess.WithPrincipal(req.Context(), &adminaccess.Principal{KeyID: "k", Policy: adminaccess.Policy{GlobalPermissions: tc.perms}}))
		out := adminUserResponse(c, user)
		raw, err := json.Marshal(out)
		require.NoError(t, err)
		if tc.want {
			require.Contains(t, string(raw), `"user_type":"enterprise"`)
		} else {
			require.NotContains(t, string(raw), "user_type")
		}
	}
}
