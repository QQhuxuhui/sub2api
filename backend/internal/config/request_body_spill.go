package config

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/viper"
)

// RequestBodySpillConfig 配置请求体落盘存储组件。Enabled 为 false 时组件不创建
// 目录、不访问磁盘，其余取值不生效。
type RequestBodySpillConfig struct {
	Enabled bool `mapstructure:"enabled"`
	// Dir 是组件专用目录；为空时取数据根目录下的 request-body-spill。
	Dir string `mapstructure:"dir"`
	// MaxBytes 是落盘占用的全局上限。
	MaxBytes int64 `mapstructure:"max_bytes"`
	// MaxUserBytes 是单用户上限；生效值不超过 MaxBytes 的一半。
	MaxUserBytes int64 `mapstructure:"max_user_bytes"`
	// MinFreeBytes：挂载点剩余低于此值时停止新的落盘。
	MinFreeBytes int64 `mapstructure:"min_free_bytes"`
	// WriteTimeoutSeconds：一次落盘超过此时长未完成即放弃，请求留在内存。
	WriteTimeoutSeconds int `mapstructure:"write_timeout_seconds"`
	// SlowWriteMS：单次文件调用超过此时长即暂停新的落盘。
	SlowWriteMS int `mapstructure:"slow_write_ms"`
	// SlowRecoverySeconds：暂停多久后放行一次试写。
	SlowRecoverySeconds int `mapstructure:"slow_recovery_seconds"`
	MaxWriters          int `mapstructure:"max_writers"`
	MaxFiles            int `mapstructure:"max_files"`
	MaxReaders          int `mapstructure:"max_readers"`
}

const requestBodySpillDirName = "request-body-spill"

func setRequestBodySpillDefaults() {
	viper.SetDefault("gateway.request_body_spill.enabled", false)
	viper.SetDefault("gateway.request_body_spill.dir", "")
	viper.SetDefault("gateway.request_body_spill.max_bytes", int64(50<<30))
	viper.SetDefault("gateway.request_body_spill.max_user_bytes", int64(25<<30))
	viper.SetDefault("gateway.request_body_spill.min_free_bytes", int64(100<<30))
	viper.SetDefault("gateway.request_body_spill.write_timeout_seconds", 5)
	viper.SetDefault("gateway.request_body_spill.slow_write_ms", 500)
	viper.SetDefault("gateway.request_body_spill.slow_recovery_seconds", 30)
	viper.SetDefault("gateway.request_body_spill.max_writers", 8)
	viper.SetDefault("gateway.request_body_spill.max_files", 4096)
	viper.SetDefault("gateway.request_body_spill.max_readers", 16)
}

// validate 只在组件开启时检查数值范围。
func (c RequestBodySpillConfig) validate() error {
	if !c.Enabled {
		return nil
	}
	const prefix = "gateway.request_body_spill."
	switch {
	case c.MaxBytes <= 0:
		return fmt.Errorf(prefix + "max_bytes must be positive")
	case c.MaxUserBytes <= 0:
		return fmt.Errorf(prefix + "max_user_bytes must be positive")
	case c.MinFreeBytes <= 0:
		return fmt.Errorf(prefix + "min_free_bytes must be positive")
	case c.WriteTimeoutSeconds <= 0:
		return fmt.Errorf(prefix + "write_timeout_seconds must be positive")
	case c.SlowWriteMS <= 0:
		return fmt.Errorf(prefix + "slow_write_ms must be positive")
	case c.SlowRecoverySeconds <= 0:
		return fmt.Errorf(prefix + "slow_recovery_seconds must be positive")
	case int64(c.SlowWriteMS) >= int64(c.WriteTimeoutSeconds)*1000:
		return fmt.Errorf(prefix + "slow_write_ms must be below write_timeout_seconds")
	case c.MaxWriters <= 0:
		return fmt.Errorf(prefix + "max_writers must be positive")
	case c.MaxFiles <= 0:
		return fmt.Errorf(prefix + "max_files must be positive")
	case c.MaxReaders <= 0:
		return fmt.Errorf(prefix + "max_readers must be positive")
	case c.MaxWriters > c.MaxFiles:
		return fmt.Errorf(prefix + "max_writers must not exceed max_files")
	}
	return nil
}

// ResolveDir 返回组件专用目录。未配置时取数据根目录（DATA_DIR 环境变量；否则
// 存在的 /app/data；否则当前目录）下的 request-body-spill。
func (c RequestBodySpillConfig) ResolveDir() string {
	if c.Dir != "" {
		return c.Dir
	}
	root := "."
	if dir := os.Getenv("DATA_DIR"); dir != "" {
		root = dir
	} else if info, err := os.Stat(requestBodySpillDockerDataDir); err == nil && info.IsDir() {
		root = requestBodySpillDockerDataDir
	}
	// 不用 filepath.Join：它会折叠 root 里的 ".."，而组件要看到原样的路径才能
	// 拒绝它（".." 跨过符号链接时，折叠后的路径是另一个目录）。
	return strings.TrimRight(root, "/") + "/" + requestBodySpillDirName
}

// 声明为变量只为测试时替换。
var requestBodySpillDockerDataDir = "/app/data"
