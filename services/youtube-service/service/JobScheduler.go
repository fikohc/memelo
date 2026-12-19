package service

import (
	"context"
	"log/slog"
	"time"

	"github.com/fikohc/memelo/youtube-service/conf"
	"go.uber.org/fx"
)

// StartJobScheduler resumes unfinished jobs at startup, then periodically
// cleans expired jobs and takes over jobs whose lease expired (e.g. of a
// crashed or scaled-down pod). Each claim takes at most StartupJobLimit jobs.
// With Kafka on, it also publishes job results that are still pending.
func StartJobScheduler(lc fx.Lifecycle, cfg *conf.Config, jobService VideoJobService) {
	interval := time.Duration(cfg.YouTube.CleanupIntervalSeconds) * time.Second
	limit := cfg.YouTube.StartupJobLimit
	log := slog.With("service", "JobScheduler")
	publishReplies := cfg.Kafka != nil && cfg.Kafka.Enabled

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	// Errors caused by stopping the scheduler are not logged.
	resume := func() {
		n, err := jobService.ResumeJobs(ctx, limit)
		if err != nil && ctx.Err() == nil {
			log.Error("Resume jobs failed", "error", err)
		} else if n > 0 {
			log.Info("Resumed jobs", "count", n)
		}
	}

	lc.Append(fx.Hook{
		OnStart: func(context.Context) error {
			go func() {
				defer close(done)
				resume()

				ticker := time.NewTicker(interval)
				defer ticker.Stop()
				for {
					select {
					case <-ctx.Done():
						return
					case <-ticker.C:
						if _, err := jobService.CleanExpiredJobs(ctx); err != nil && ctx.Err() == nil {
							log.Error("Clean expired jobs failed", "error", err)
						}
						resume()
						if publishReplies {
							if _, err := jobService.PublishPendingReplies(ctx); err != nil && ctx.Err() == nil {
								log.Error("Publish pending replies failed", "error", err)
							}
						}
					}
				}
			}()
			return nil
		},
		OnStop: func(stopCtx context.Context) error {
			cancel()
			select {
			case <-done:
			case <-stopCtx.Done():
			}
			return jobService.Shutdown(stopCtx)
		},
	})
}
