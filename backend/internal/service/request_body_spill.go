package service

import (
	"encoding/json"
	"time"

	"go.uber.org/zap"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/bodyspill"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
)

// RequestBodySpill 持有请求体落盘存储组件。组件未开启或初始化失败时 Store 为
// nil，调用方据此按「不落盘」处理。
type RequestBodySpill struct {
	store *bodyspill.Store
}

// ProvideRequestBodySpill 按配置打开落盘存储组件，并把它的指标接进缓冲区观测的
// 分钟数据。开关关闭时不解析目录、不访问磁盘、不起协程；初始化失败只记日志，
// 服务照常启动。
func ProvideRequestBodySpill(cfg *config.Config, obs *BodyBufferObservationService) *RequestBodySpill {
	spill := &RequestBodySpill{}
	if cfg == nil || !cfg.Gateway.RequestBodySpill.Enabled {
		return spill
	}
	c := cfg.Gateway.RequestBodySpill
	store, err := bodyspill.Open(bodyspill.Config{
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
		return spill
	}
	spill.store = store
	obs.SetSpillStats(requestBodySpillStats(store))
	logger.L().Info("request_body_spill.opened", zap.String("dir", c.ResolveDir()))
	return spill
}

// requestBodySpillStats 把组件某一分钟的指标序列化成分钟数据里的 spill 字段。
func requestBodySpillStats(store *bodyspill.Store) BodyBufferSpillStatsFunc {
	return func(minute time.Time, instant bool) json.RawMessage {
		stats, ok := store.TakeMinute(minute, instant)
		if !ok {
			return nil
		}
		raw, err := json.Marshal(stats)
		if err != nil {
			return nil
		}
		return raw
	}
}

// Store 返回落盘存储组件；未开启时为 nil。
func (r *RequestBodySpill) Store() *bodyspill.Store {
	if r == nil {
		return nil
	}
	return r.store
}

// Stop 停止新的落盘与后台采样。
func (r *RequestBodySpill) Stop() {
	if r == nil || r.store == nil {
		return
	}
	r.store.Close()
}
