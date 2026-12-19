package job

import (
	"context"
	"log/slog"
	"time"

	"go.uber.org/fx"
)

// TickInterval is how often the scheduler ticks the engine.
type TickInterval time.Duration

// StartScheduler ticks the engine while the app runs: it starts due jobs
// (retries, jobs woken while all workers were busy, jobs of dead pods), fails
// overdue jobs, re-sends unanswered requests and purges finished jobs. On
// stop it shuts the engine down.
func StartScheduler(lc fx.Lifecycle, engine Engine, interval TickInterval) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	log := slog.With("service", "TelegramJobScheduler")

	lc.Append(fx.Hook{
		OnStart: func(context.Context) error {
			go func() {
				defer close(done)
				t := time.NewTicker(time.Duration(interval))
				defer t.Stop()
				for {
					engine.Tick(ctx)
					select {
					case <-ctx.Done():
						return
					case <-t.C:
					}
				}
			}()
			log.Info("Scheduler started", "interval", time.Duration(interval))
			return nil
		},
		OnStop: func(stopCtx context.Context) error {
			cancel()
			<-done
			return engine.Shutdown(stopCtx)
		},
	})
}
