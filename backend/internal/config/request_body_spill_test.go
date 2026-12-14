package config

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRequestBodySpillDefaults(t *testing.T) {
	resetViperWithJWTSecret(t)
	cfg, err := Load()
	require.NoError(t, err)
	require.Equal(t, RequestBodySpillConfig{
		Enabled:             false,
		Dir:                 "",
		MaxBytes:            50 << 30,
		MaxUserBytes:        25 << 30,
		MinFreeBytes:        100 << 30,
		WriteTimeoutSeconds: 5,
		SlowWriteMS:         500,
		SlowRecoverySeconds: 30,
		MaxWriters:          8,
		MaxFiles:            4096,
		MaxReaders:          16,

		HighWatermarkPercent: 60,
		LowWatermarkPercent:  40,
		MinBodyBytes:         1 << 20,
		ReadTimeoutSeconds:   5,
		ReadReservePercent:   5,
	}, cfg.Gateway.RequestBodySpill)
}

func TestRequestBodySpillEnvOverride(t *testing.T) {
	resetViperWithJWTSecret(t)
	t.Setenv("GATEWAY_REQUEST_BODY_SPILL_ENABLED", "true")
	t.Setenv("GATEWAY_REQUEST_BODY_SPILL_DIR", "/srv/spill")
	t.Setenv("GATEWAY_REQUEST_BODY_SPILL_MAX_BYTES", "1073741824")
	t.Setenv("GATEWAY_REQUEST_BODY_SPILL_MAX_WRITERS", "2")
	cfg, err := Load()
	require.NoError(t, err)
	spill := cfg.Gateway.RequestBodySpill
	require.True(t, spill.Enabled)
	require.Equal(t, "/srv/spill", spill.Dir)
	require.EqualValues(t, 1<<30, spill.MaxBytes)
	require.Equal(t, 2, spill.MaxWriters)
	require.Equal(t, "/srv/spill", spill.ResolveDir())
}

// 数值范围只在开启时校验；关闭时已解码的任何取值都不报错。
func TestRequestBodySpillValidation(t *testing.T) {
	valid := RequestBodySpillConfig{
		Enabled: true, MaxBytes: 1, MaxUserBytes: 1, MinFreeBytes: 1,
		WriteTimeoutSeconds: 5, SlowWriteMS: 500, SlowRecoverySeconds: 30,
		MaxWriters: 2, MaxFiles: 2, MaxReaders: 1,
		HighWatermarkPercent: 60, LowWatermarkPercent: 40, MinBodyBytes: 1, ReadTimeoutSeconds: 5, ReadReservePercent: 5,
	}
	require.NoError(t, valid.validate())

	for name, mutate := range map[string]func(*RequestBodySpillConfig){
		"max_bytes":              func(c *RequestBodySpillConfig) { c.MaxBytes = 0 },
		"max_user_bytes":         func(c *RequestBodySpillConfig) { c.MaxUserBytes = -1 },
		"min_free_bytes":         func(c *RequestBodySpillConfig) { c.MinFreeBytes = 0 },
		"write_timeout_seconds":  func(c *RequestBodySpillConfig) { c.WriteTimeoutSeconds = 0 },
		"slow_write_ms":          func(c *RequestBodySpillConfig) { c.SlowWriteMS = 0 },
		"slow_recovery_seconds":  func(c *RequestBodySpillConfig) { c.SlowRecoverySeconds = 0 },
		"slow_write_ms must be":  func(c *RequestBodySpillConfig) { c.SlowWriteMS = 5000 },
		"max_writers":            func(c *RequestBodySpillConfig) { c.MaxWriters = 0 },
		"max_files":              func(c *RequestBodySpillConfig) { c.MaxFiles = 0 },
		"max_readers":            func(c *RequestBodySpillConfig) { c.MaxReaders = 0 },
		"must not exceed":        func(c *RequestBodySpillConfig) { c.MaxWriters = 3 },
		"high_watermark_percent": func(c *RequestBodySpillConfig) { c.HighWatermarkPercent = 101 },
		"low_watermark_percent":  func(c *RequestBodySpillConfig) { c.LowWatermarkPercent = 60 },
		"min_body_bytes":         func(c *RequestBodySpillConfig) { c.MinBodyBytes = 0 },
		"read_timeout_seconds":   func(c *RequestBodySpillConfig) { c.ReadTimeoutSeconds = 0 },
		"read_reserve_percent":   func(c *RequestBodySpillConfig) { c.ReadReservePercent = 51 },
	} {
		broken := valid
		mutate(&broken)
		err := broken.validate()
		require.Error(t, err, name)
		require.Contains(t, err.Error(), name)

		broken.Enabled = false
		require.NoError(t, broken.validate(), "%s is not checked while disabled", name)
	}

	// 接进了整体校验：开启且取值非法时加载失败，关闭时照常加载。
	resetViperWithJWTSecret(t)
	t.Setenv("GATEWAY_REQUEST_BODY_SPILL_MAX_WRITERS", "0")
	_, err := Load()
	require.NoError(t, err)
	t.Setenv("GATEWAY_REQUEST_BODY_SPILL_ENABLED", "true")
	_, err = Load()
	require.ErrorContains(t, err, "gateway.request_body_spill.max_writers")
}

func TestRequestBodySpillResolveDir(t *testing.T) {
	original := requestBodySpillDockerDataDir
	t.Cleanup(func() { requestBodySpillDockerDataDir = original })

	t.Setenv("DATA_DIR", "")
	requestBodySpillDockerDataDir = filepath.Join(t.TempDir(), "missing")
	require.Equal(t, "./request-body-spill", RequestBodySpillConfig{}.ResolveDir())

	docker := t.TempDir()
	requestBodySpillDockerDataDir = docker
	require.Equal(t, filepath.Join(docker, "request-body-spill"), RequestBodySpillConfig{}.ResolveDir())

	t.Setenv("DATA_DIR", "/var/lib/app")
	require.Equal(t, "/var/lib/app/request-body-spill", RequestBodySpillConfig{}.ResolveDir())
	require.Equal(t, "/x", RequestBodySpillConfig{Dir: "/x"}.ResolveDir())

	// 数据根目录里的 ".." 原样保留，交给组件去拒绝；末尾的斜杠不重复。
	t.Setenv("DATA_DIR", "/base/link/..")
	require.Equal(t, "/base/link/../request-body-spill", RequestBodySpillConfig{}.ResolveDir())
	t.Setenv("DATA_DIR", "/var/lib/app/")
	require.Equal(t, "/var/lib/app/request-body-spill", RequestBodySpillConfig{}.ResolveDir())
}
