//go:build unit

package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"sync"

	"github.com/Wei-Shaw/sub2api/internal/config"
)

// Test helpers for the cache fill tests. On dev these live in the Anthropic
// failover rule tests, which this branch does not have; the cacheFill prefix
// keeps them from colliding if those are ported later.

type cacheFillSettingRepo struct {
	gatewayTTLSettingRepo
	mu        sync.Mutex
	getErr    error
	beforeGet func()
}

func (r *cacheFillSettingRepo) GetValue(_ context.Context, key string) (string, error) {
	if r.beforeGet != nil {
		r.beforeGet()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.getErr != nil {
		return "", r.getErr
	}
	v, ok := r.data[key]
	if !ok {
		return "", ErrSettingNotFound
	}
	return v, nil
}

func (r *cacheFillSettingRepo) Set(_ context.Context, key, value string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.data[key] = value
	return nil
}

func newCacheFillSettingRepo() *cacheFillSettingRepo {
	return &cacheFillSettingRepo{gatewayTTLSettingRepo: gatewayTTLSettingRepo{data: map[string]string{}}}
}

func cacheFillGroupID(id int64) *int64 { return &id }

func cacheFillUpstreamResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader([]byte(body))),
	}
}

func cacheFillTestGatewayService() *GatewayService {
	return &GatewayService{cfg: &config.Config{
		Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}},
	}}
}
