package routes

import (
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestGeminiInteractionsV1ChainMatchesV1Beta 断言 /v1/interactions 别名组与 /v1beta 组的中间件逐条一致，
// 别名不能漏挂或多挂（鉴权、准入、字段冲突、流式前导、意图路由等）。
func TestGeminiInteractionsV1ChainMatchesV1Beta(t *testing.T) {
	src, err := os.ReadFile("gateway.go")
	require.NoError(t, err)
	uses := func(group string) []string {
		re := regexp.MustCompile(`(?m)^\s*` + regexp.QuoteMeta(group) + `\.Use\((.*)\)\s*$`)
		var out []string
		for _, m := range re.FindAllStringSubmatch(string(src), -1) {
			out = append(out, strings.TrimSpace(m[1]))
		}
		return out
	}
	gemini := uses("gemini")
	alias := uses("geminiInteractionsV1")
	require.NotEmpty(t, gemini)
	require.Equal(t, gemini, alias)
}

func TestGeminiInteractionsRoutesRegistered(t *testing.T) {
	router := newGatewayRoutesTestRouter()
	got := map[string]bool{}
	for _, r := range router.Routes() {
		got[r.Method+" "+r.Path] = true
	}
	for _, want := range []string{
		http.MethodPost + " /v1beta/interactions",
		http.MethodGet + " /v1beta/interactions/:interactionID",
		http.MethodPost + " /v1/interactions",
		http.MethodGet + " /v1/interactions/:interactionID",
	} {
		require.Truef(t, got[want], want)
	}
}
