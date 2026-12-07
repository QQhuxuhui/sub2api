//go:build unit

package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const testExternalLoginSecret = "0123456789abcdef0123456789abcdef" // 32 bytes

func TestExternalLoginConfigValidate(t *testing.T) {
	for _, tc := range []struct {
		name, secret, url string
		wantErr           bool
	}{
		{"all empty disables", "", "", false},
		{"valid", testExternalLoginSecret, "https://monitor.example.com/sso", false},
		{"valid with port", testExternalLoginSecret, "https://monitor.example.com:8443/sso", false},
		{"only secret", testExternalLoginSecret, "", true},
		{"only url", "", "https://monitor.example.com/sso", true},
		{"31 byte secret", testExternalLoginSecret[:31], "https://monitor.example.com/sso", true},
		{"http", testExternalLoginSecret, "http://monitor.example.com/sso", true},
		{"http localhost", testExternalLoginSecret, "http://localhost/sso", true},
		{"relative", testExternalLoginSecret, "/sso", true},
		{"query", testExternalLoginSecret, "https://monitor.example.com/sso?a=1", true},
		{"empty query", testExternalLoginSecret, "https://monitor.example.com/sso?", true},
		{"fragment", testExternalLoginSecret, "https://monitor.example.com/sso#x", true},
		{"userinfo", testExternalLoginSecret, "https://u:p@monitor.example.com/sso", true},
		{"wrong path", testExternalLoginSecret, "https://monitor.example.com/login", true},
		{"trailing slash", testExternalLoginSecret, "https://monitor.example.com/sso/", true},
		{"root path", testExternalLoginSecret, "https://monitor.example.com", true},
		{"no host", testExternalLoginSecret, "https:///sso", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := ExternalLoginConfig{Secret: tc.secret, ReturnURL: tc.url}
			err := c.Validate()
			if tc.wantErr {
				require.Error(t, err)
				if tc.secret != "" {
					require.NotContains(t, err.Error(), tc.secret, "error must not leak the secret")
				}
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestExternalLoginEnabled(t *testing.T) {
	var nilCfg *Config
	require.False(t, nilCfg.ExternalLoginEnabled())
	require.False(t, (&Config{}).ExternalLoginEnabled())
	cfg := &Config{ExternalLogin: ExternalLoginConfig{Secret: testExternalLoginSecret, ReturnURL: "https://m.example.com/sso"}}
	require.True(t, cfg.ExternalLoginEnabled())
}

func TestLoadExternalLogin(t *testing.T) {
	t.Run("unset is disabled", func(t *testing.T) {
		resetViperWithJWTSecret(t)
		t.Setenv("EXTERNAL_LOGIN_SECRET", "")
		t.Setenv("EXTERNAL_LOGIN_RETURN_URL", "")
		cfg, err := Load()
		require.NoError(t, err)
		require.False(t, cfg.ExternalLoginEnabled())
	})

	t.Run("environment variables enable it", func(t *testing.T) {
		resetViperWithJWTSecret(t)
		secret := " " + testExternalLoginSecret + " " // 原始字节，不 trim
		t.Setenv("EXTERNAL_LOGIN_SECRET", secret)
		t.Setenv("EXTERNAL_LOGIN_RETURN_URL", "https://monitor.example.com/sso")
		cfg, err := Load()
		require.NoError(t, err)
		require.True(t, cfg.ExternalLoginEnabled())
		require.Equal(t, secret, cfg.ExternalLogin.Secret)
		require.Equal(t, "https://monitor.example.com/sso", cfg.ExternalLogin.ReturnURL)
	})

	t.Run("return_url from yaml with secret from env", func(t *testing.T) {
		resetViperWithJWTSecret(t)
		t.Setenv("EXTERNAL_LOGIN_SECRET", testExternalLoginSecret)
		t.Setenv("EXTERNAL_LOGIN_RETURN_URL", "")
		configFile := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(configFile, []byte("external_login:\n  return_url: https://monitor.example.com/sso\n"), 0o600))
		t.Setenv("CONFIG_FILE", configFile)
		cfg, err := Load()
		require.NoError(t, err)
		require.True(t, cfg.ExternalLoginEnabled())
	})

	t.Run("secret in yaml only is ignored", func(t *testing.T) {
		resetViperWithJWTSecret(t)
		t.Setenv("EXTERNAL_LOGIN_SECRET", "")
		t.Setenv("EXTERNAL_LOGIN_RETURN_URL", "")
		configFile := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(configFile, []byte("external_login:\n  secret: "+testExternalLoginSecret+"\n"), 0o600))
		t.Setenv("CONFIG_FILE", configFile)
		cfg, err := Load()
		require.NoError(t, err)
		require.False(t, cfg.ExternalLoginEnabled())
		require.Empty(t, cfg.ExternalLogin.Secret)
	})

	t.Run("secret in yaml does not complete a half config", func(t *testing.T) {
		resetViperWithJWTSecret(t)
		t.Setenv("EXTERNAL_LOGIN_SECRET", "")
		t.Setenv("EXTERNAL_LOGIN_RETURN_URL", "")
		configFile := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(configFile, []byte("external_login:\n  secret: "+testExternalLoginSecret+"\n  return_url: https://monitor.example.com/sso\n"), 0o600))
		t.Setenv("CONFIG_FILE", configFile)
		_, err := Load()
		require.Error(t, err)
		require.NotContains(t, err.Error(), testExternalLoginSecret)
	})

	t.Run("half config fails startup without leaking secret", func(t *testing.T) {
		resetViperWithJWTSecret(t)
		t.Setenv("EXTERNAL_LOGIN_SECRET", testExternalLoginSecret)
		t.Setenv("EXTERNAL_LOGIN_RETURN_URL", "")
		_, err := Load()
		require.Error(t, err)
		require.False(t, strings.Contains(err.Error(), testExternalLoginSecret))
	})

	t.Run("non /sso path fails startup", func(t *testing.T) {
		resetViperWithJWTSecret(t)
		t.Setenv("EXTERNAL_LOGIN_SECRET", testExternalLoginSecret)
		t.Setenv("EXTERNAL_LOGIN_RETURN_URL", "https://monitor.example.com/callback")
		_, err := Load()
		require.Error(t, err)
	})
}
