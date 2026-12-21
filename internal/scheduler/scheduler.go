// Package scheduler 定时任务：仅保留 token 主动续期循环（12h）。
package scheduler

import (
	"context"
	"errors"
	"log"
	"time"

	"mobilework2api-panel/internal/logfmt"
	"mobilework2api-panel/internal/mwauth"
	"mobilework2api-panel/internal/pool"
)

const (
	DefaultInterval    = 12 * time.Hour
	DefaultBackoffBase = 60 * time.Second
	DefaultBackoffMax  = 30 * time.Minute
	deadThreshold      = 24
)

// Config 调度器依赖。
type Config struct {
	Pool  *pool.Pool
	OAuth *mwauth.OAuthClient
	// 以下为测试可覆盖项；<=0 使用默认。
	Interval    time.Duration
	BackoffBase time.Duration
	BackoffMax  time.Duration
}

// Scheduler 调度器。
type Scheduler struct {
	cfg Config
}

// New 构建。
func New(cfg Config) *Scheduler {
	if cfg.Interval <= 0 {
		cfg.Interval = DefaultInterval
	}
	if cfg.BackoffBase <= 0 {
		cfg.BackoffBase = DefaultBackoffBase
	}
	if cfg.BackoffMax <= 0 {
		cfg.BackoffMax = DefaultBackoffMax
	}
	return &Scheduler{cfg: cfg}
}

// Run 后台续期循环：每 Interval 主动续期全量 token；失败指数退避重试。
func (s *Scheduler) Run(ctx context.Context) {
	backoff := s.cfg.BackoffBase
	consecutiveFails := 0
	for {
		if err := s.renewAll(ctx); err != nil {
			consecutiveFails++
			if consecutiveFails == deadThreshold {
				log.Printf("ERROR: [scheduler] token 续期连续失败 %d 次，已降频至 %s 重试", consecutiveFails, s.cfg.BackoffMax)
			}
			log.Printf("WARN: [scheduler] token 主动续期失败（第 %d 次）: %v，%s 后重试", consecutiveFails, err, backoff)
			if !sleepCtx(ctx, backoff) {
				return
			}
			backoff *= 2
			if backoff > s.cfg.BackoffMax {
				backoff = s.cfg.BackoffMax
			}
			continue
		}
		if consecutiveFails > 0 {
			log.Printf("[scheduler] token 主动续期恢复（此前连续失败 %d 次）", consecutiveFails)
		}
		consecutiveFails = 0
		backoff = s.cfg.BackoffBase
		if !sleepCtx(ctx, s.cfg.Interval) {
			return
		}
	}
}

// RunRenewNow 立即对全部非禁用账号续期一次（供测试/手动触发）。
func (s *Scheduler) RunRenewNow(ctx context.Context) error {
	return s.renewAll(ctx)
}

func (s *Scheduler) renewAll(ctx context.Context) error {
	if s.cfg.Pool == nil || s.cfg.OAuth == nil {
		return errors.New("scheduler missing pool or oauth client")
	}
	var firstErr error
	total, failed := 0, 0
	for _, st := range s.cfg.Pool.List() {
		if st.Disabled {
			continue
		}
		cred := s.cfg.Pool.AuthByUID(st.UID)
		if cred == nil || cred.AccessTokenValue() == "" {
			continue
		}
		total++
		if _, err := cred.Renew(ctx, s.cfg.OAuth); err != nil {
			failed++
			if firstErr == nil {
				firstErr = err
			}
			log.Printf("WARN: [scheduler] renew %s: %v", logfmt.Label(st.UID, st.Nickname), err)
		}
	}
	// 部分账号失败不阻断其他账号的下一次 12h 调度；仅全部失败时让外层退避重试。
	if total > 0 && failed == total {
		return firstErr
	}
	return nil
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
