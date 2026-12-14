package service

import (
	"time"

	"go.uber.org/zap"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/bodyspill"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
)

// RequestBodySpill 持有请求体落盘存储组件与它的进程级控制器。组件未开启或初始化
// 失败时 Store 为 nil；控制器始终存在，只是不会有请求成为落盘候选。
type RequestBodySpill struct {
	store   *bodyspill.Store
	control *RequestBodySpillControl
}

// ProvideRequestBodySpill 按配置打开落盘存储组件，建立控制器并把指标接进缓冲区
// 观测的分钟数据。组件开关关闭时不解析目录、不访问磁盘；初始化失败只记日志，
// 服务照常启动。控制器会读取运营设置并定时刷新。
func ProvideRequestBodySpill(cfg *config.Config, obs *BodyBufferObservationService, settingRepo SettingRepository, gateway *OpenAIGatewayService) *RequestBodySpill {
	spill := &RequestBodySpill{}
	var store bodySpillStore
	if cfg != nil && cfg.Gateway.RequestBodySpill.Enabled {
		c := cfg.Gateway.RequestBodySpill
		opened, err := bodyspill.Open(bodyspill.Config{
			Dir:          c.ResolveDir(),
			MaxBytes:     c.MaxBytes,
			MaxUserBytes: c.MaxUserBytes,
			MinFreeBytes: c.MinFreeBytes,
			MaxBodyBytes: cfg.Gateway.MaxBodySize,
			WriteTimeout: time.Duration(c.WriteTimeoutSeconds) * time.Second,
			SlowWrite:    time.Duration(c.SlowWriteMS) * time.Millisecond,
			SlowRecovery: time.Duration(c.SlowRecoverySeconds) * time.Second,
			MaxWriters:   c.MaxWriters,
			MaxFiles:     c.MaxFiles,
			MaxReaders:   c.MaxReaders,
		})
		if err != nil {
			logger.L().Error("request_body_spill.open_failed", zap.Error(err))
		} else {
			spill.store = opened
			store = realBodySpillStore{opened}
			logger.L().Info("request_body_spill.opened", zap.String("dir", c.ResolveDir()))
		}
	}
	spill.control = newRequestBodySpillControl(cfg, store, settingRepo, time.Now)
	if store != nil {
		obs.SetSpillStats(spill.control.spillStats())
	}
	spill.control.Start()
	if gateway != nil {
		gateway.SetRequestBodySpill(spill.control)
	}
	return spill
}

// Store 返回落盘存储组件；未开启时为 nil。
func (r *RequestBodySpill) Store() *bodyspill.Store {
	if r == nil {
		return nil
	}
	return r.store
}

// Control 返回进程级控制器。
func (r *RequestBodySpill) Control() *RequestBodySpillControl {
	if r == nil {
		return nil
	}
	return r.control
}

// Stop 停止设置刷新、新的落盘与后台采样。
func (r *RequestBodySpill) Stop() {
	if r == nil {
		return
	}
	r.control.Stop()
	if r.store != nil {
		r.store.Close()
	}
}
