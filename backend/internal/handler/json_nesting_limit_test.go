package handler

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Running out of goroutine stack cannot be recovered: it ends the process and
// every request in it. If the nesting limit is lost, these tests do not fail,
// they take the test binary down.
const deepJSONNesting = 16 << 20

func TestDeeplyNestedRequestBodyIsRejected(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := newOpenAIHandlerForPreviousResponseIDValidation(t, nil)
	groupID := int64(1)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{ID: 1, GroupID: &groupID, User: &service.User{ID: 1}})
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1, Concurrency: 1})
	})
	router.Use(middleware.RejectConflictingRequestFields())
	router.POST("/v1/responses", h.Responses)
	router.POST("/v1/chat/completions", h.ChatCompletions)
	server := httptest.NewServer(router)
	defer server.Close()

	for name, body := range map[string]string{
		"arrays":  `{"model":"gpt-6.2-sol","input":` + strings.Repeat("[", deepJSONNesting),
		"objects": `{"model":"gpt-6.2-sol","input":` + strings.Repeat(`{"a":`, deepJSONNesting/4),
	} {
		for _, path := range []string{"/v1/responses", "/v1/chat/completions"} {
			t.Run(name+path, func(t *testing.T) {
				resp, err := http.Post(server.URL+path, "application/json", strings.NewReader(body))
				require.NoError(t, err)
				defer func() { _ = resp.Body.Close() }()
				message, err := io.ReadAll(resp.Body)
				require.NoError(t, err)
				require.Equal(t, http.StatusBadRequest, resp.StatusCode, string(message))
			})
		}
	}
}

// Guards the replace line in go.mod: every gjson validity check in the gateway,
// for requests, upstream replies and JSON inside strings, relies on it.
func TestGJSONValidLimitsNesting(t *testing.T) {
	for _, pair := range [][2]string{{"[", "]"}, {`{"a":`, "}"}} {
		nested := func(depth int) string { return strings.Repeat(pair[0], depth) + "1" + strings.Repeat(pair[1], depth) }
		require.True(t, gjson.Valid(nested(10000)))
		require.False(t, gjson.Valid(nested(10001)))
		require.False(t, gjson.ValidBytes([]byte(nested(deepJSONNesting/4))))
	}
}

func TestHasUniqueJSONMembersLimitsNesting(t *testing.T) {
	nested := func(depth int) []byte {
		return []byte(strings.Repeat("[", depth) + strings.Repeat("]", depth))
	}
	require.True(t, hasUniqueJSONMembers(nested(10000)))
	require.False(t, hasUniqueJSONMembers(nested(10001)))
	require.False(t, hasUniqueJSONMembers(nested(deepJSONNesting)))
	require.False(t, validCodexPageSnapshot(string(nested(deepJSONNesting))))
}
