//go:build unit

package service

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// 互通固定向量：与 tom-monitor internal/auth/sso.go SignTicket 生成的字面量逐字节相等。
func TestExternalLoginTicketCrossRepoVector(t *testing.T) {
	const (
		wantFP     = "373cb9d928e5e8cae4f351d0f9bdb59bb61dcabd5cfe106bad5b976662e5176d"
		wantTicket = "eyJ2IjoxLCJhdWQiOiJ0b20tbW9uaXRvciIsInVpZCI6NywiaWF0IjoxODAwMDAwMDAwLCJleHAiOjE4MDAwMDAwNjAsIm5vbmNlIjoiYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYSIsImZwIjoiMzczY2I5ZDkyOGU1ZThjYWU0ZjM1MWQwZjliZGI1OWJiNjFkY2FiZDVjZmUxMDZiYWQ1Yjk3NjY2MmU1MTc2ZCJ9.dvPrKZLgL2daUDxtU6aBERGJbzxmWwRMoUaDPhAdRmQ"
	)
	fp := ExternalLoginFingerprint(" A@x.com ", "hash")
	require.Equal(t, wantFP, fp)

	ticket := SignExternalLoginTicket([]byte("0123456789abcdef0123456789abcdef"), ExternalLoginTicket{
		V:     1,
		Aud:   "tom-monitor",
		UID:   7,
		Iat:   1800000000,
		Exp:   1800000060,
		Nonce: strings.Repeat("a", 43),
		FP:    fp,
	})
	require.Equal(t, wantTicket, ticket)
	require.Equal(t, "tom-monitor", ExternalLoginAudience)
	require.Equal(t, 1, ExternalLoginTicketVersion)
	require.Equal(t, 60, ExternalLoginTicketTTLSeconds)
}

func TestExternalLoginFingerprintChangesWithCredentials(t *testing.T) {
	base := ExternalLoginFingerprint("a@x.com", "hash")
	require.Equal(t, base, ExternalLoginFingerprint("  A@X.COM ", "hash"))
	require.NotEqual(t, base, ExternalLoginFingerprint("b@x.com", "hash"))
	require.NotEqual(t, base, ExternalLoginFingerprint("a@x.com", "hash2"))
}

func TestValidExternalLoginNonce(t *testing.T) {
	require.True(t, ValidExternalLoginNonce(strings.Repeat("a", 43)))
	require.True(t, ValidExternalLoginNonce(strings.Repeat("Z", 20)+"-_"+strings.Repeat("9", 21)))
	for _, bad := range []string{
		"",
		strings.Repeat("a", 42),
		strings.Repeat("a", 44),
		strings.Repeat("a", 42) + "+",
		strings.Repeat("a", 42) + "/",
		strings.Repeat("a", 42) + "=",
		strings.Repeat("a", 42) + "\n",
	} {
		require.False(t, ValidExternalLoginNonce(bad), "%q", bad)
	}
}

func TestValidUserType(t *testing.T) {
	require.True(t, ValidUserType(UserTypeNormal))
	require.True(t, ValidUserType(UserTypeEnterprise))
	for _, bad := range []string{"", "Normal", "admin", "enterprise "} {
		require.False(t, ValidUserType(bad), "%q", bad)
	}
}

func TestRedactAuditQueryOmitsRedirectNonce(t *testing.T) {
	nonce := strings.Repeat("N", 43)
	raw := "redirect=%2Fexternal-login%3Fnonce%3D" + nonce + "%26x%3D1&provider=linuxdo"
	got := RedactAuditQuery(raw)
	require.NotContains(t, got, nonce)
	require.Contains(t, got, "provider=linuxdo")
	require.Contains(t, got, "%2Fexternal-login%3Fnonce%3D%3Comitted%3E%26x%3D1")

	// 未编码形式同样处理。
	raw = "redirect=/external-login?nonce=" + nonce
	got = RedactAuditQuery(raw)
	require.NotContains(t, got, nonce)

	// 不含 nonce 的 redirect 原样保留。
	require.Equal(t, "redirect=%2Fdashboard&a=b", RedactAuditQuery("redirect=%2Fdashboard&a=b"))
}
