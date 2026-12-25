package service

import (
	"context"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
)

// IQShowcaseRunner ticks every minute to start due checks, look up the routes
// of recent requests and send queued alerts, and runs hourly maintenance.
// Cross-instance exclusion comes from the database, so every instance can tick.
type IQShowcaseRunner struct {
	svc       *IQShowcaseService
	stopCh    chan struct{}
	wg        sync.WaitGroup
	startOnce sync.Once
	stopOnce  sync.Once
}

func NewIQShowcaseRunner(svc *IQShowcaseService) *IQShowcaseRunner {
	return &IQShowcaseRunner{svc: svc, stopCh: make(chan struct{})}
}

func (r *IQShowcaseRunner) Start() {
	if r == nil || r.svc == nil {
		return
	}
	r.startOnce.Do(func() {
		r.wg.Add(1)
		go r.loop()
		logger.LegacyPrintf("service.iq_showcase", "[IQShowcase] runner started (tick=1m)")
	})
}

// Stop ends the ticker, then cancels running rounds and waits for them.
func (r *IQShowcaseRunner) Stop() {
	if r == nil {
		return
	}
	r.stopOnce.Do(func() {
		close(r.stopCh)
		r.wg.Wait()
		r.svc.Stop()
	})
}

func (r *IQShowcaseRunner) loop() {
	defer r.wg.Done()
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	lastMaintenance := time.Time{}
	seeded := false
	for {
		// Nothing runs before the built-in set and prompt are there.
		if !seeded {
			seeded = r.with(30*time.Second, func(ctx context.Context) error { return r.svc.Seed(ctx) }) == nil
		}
		select {
		case <-r.stopCh:
			return
		case <-tick.C:
		}
		if !seeded {
			continue
		}
		if time.Since(lastMaintenance) >= time.Hour {
			_ = r.with(30*time.Second, func(ctx context.Context) error { r.svc.Maintenance(ctx); return nil })
			lastMaintenance = time.Now()
		}
		_ = r.with(30*time.Second, func(ctx context.Context) error { r.svc.RunDue(ctx); return nil })
		_ = r.with(30*time.Second, r.svc.ResolveRoutes)
		_ = r.with(time.Minute, r.svc.SendPendingAlerts)
	}
}

func (r *IQShowcaseRunner) with(timeout time.Duration, fn func(ctx context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	err := fn(ctx)
	if err != nil {
		logger.LegacyPrintf("service.iq_showcase", "[IQShowcase] runner: %v", err)
	}
	return err
}
