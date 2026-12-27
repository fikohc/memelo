package job

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/fikohc/memelo/storage-service/conf"
	"github.com/fikohc/memelo/storage-service/entity"
	"go.uber.org/fx"
)

const (
	// pendingResendAfter is how old a pending request must be before the
	// scheduler sends it: younger ones are still being sent by their job.
	pendingResendAfter = 5 * time.Second
	// resendClaim is how long a claimed resend is hidden from other pods.
	resendClaim = 30 * time.Second
)

// Tick does one round of background work:
//  1. run runnable jobs (new, retried, woken up, or of a crashed pod)
//  2. send requests again that were not sent or got no response in time
//  3. fail jobs past their deadline
//  4. publish pending results
//  5. delete the owned objects of finished jobs
//  6. purge finished, cleaned jobs past their TTL
//  7. the housekeeping steps of other parts of the service
func (e *engineImpl) Tick(ctx context.Context) {
	steps := []struct {
		name string
		fn   func(context.Context) error
	}{
		{"claim runnable jobs", e.claimRunnable},
		{"resend requests", e.resendRequests},
		{"fail overdue jobs", e.failOverdue},
		{"publish pending results", e.publishPendingReplies},
		{"clean finished jobs", e.cleanFinished},
		{"purge old jobs", e.purge},
	}
	for _, h := range e.steps {
		steps = append(steps, struct {
			name string
			fn   func(context.Context) error
		}{h.Name, h.Run})
	}
	for _, s := range steps {
		if ctx.Err() != nil {
			return
		}
		if err := s.fn(ctx); err != nil && ctx.Err() == nil {
			e.log.Error("Job scheduler step failed", "step", s.name, "error", err)
		}
	}
}

func (e *engineImpl) claimRunnable(ctx context.Context) error {
	// Take only as many jobs as there are free slots.
	taken := 0
take:
	for taken < e.cfg.ClaimLimit {
		select {
		case e.slots <- struct{}{}:
			taken++
		default:
			break take
		}
	}
	if taken == 0 {
		return nil
	}

	jobs, err := e.storage.ClaimRunnable(ctx, e.owner, e.lease, taken)
	for range taken - len(jobs) {
		<-e.slots
	}
	if err != nil {
		return err
	}
	for i := range jobs {
		j := &jobs[i]
		e.wg.Go(func() {
			defer func() { <-e.slots }()
			e.run(j)
		})
	}
	return nil
}

func (e *engineImpl) resendRequests(ctx context.Context) error {
	now := e.now()
	reqs, err := e.storage.ClaimResends(ctx, now.Add(-pendingResendAfter), now.Add(resendClaim), e.cfg.ClaimLimit)
	if err != nil {
		return err
	}
	var resend []entity.JobRequest
	for _, req := range reqs {
		if req.Sends >= e.cfg.MaxRequestSends {
			e.log.Warn("Request got no response, failing it", "requestId", req.Id, "jobId", req.JobId, "sends", req.Sends)
			resp := &entity.FfmpegResponse{
				State: entity.FfmpegResponseFailed,
				Error: fmt.Sprintf("no response after %d sends", req.Sends),
			}
			if err := e.HandleResponse(ctx, req.Id, resp); err != nil {
				return err
			}
			continue
		}
		resend = append(resend, req)
	}
	if len(resend) > 0 {
		e.log.Info("Sending requests again", "count", len(resend))
		e.send(ctx, resend)
	}
	return nil
}

func (e *engineImpl) failOverdue(ctx context.Context) error {
	jobs, err := e.storage.ClaimOverdue(ctx, e.owner, e.lease, e.cfg.ClaimLimit)
	if err != nil {
		return err
	}
	for i := range jobs {
		e.terminate(ctx, &jobs[i], entity.JobStatusFailed, "deadline exceeded in status "+string(jobs[i].Status))
	}
	return nil
}

func (e *engineImpl) publishPendingReplies(ctx context.Context) error {
	jobs, err := e.storage.ClaimPendingReplies(ctx, e.owner, e.lease, e.cfg.ClaimLimit)
	if err != nil {
		return err
	}
	for i := range jobs {
		e.publishReply(ctx, &jobs[i], e.owner)
	}
	return nil
}

// cleanFinished deletes the objects finished jobs reserved, row by row, so
// the progress survives a crash. A job whose objects are all gone is cleaned;
// on an error its lease lapses and a later tick retries.
func (e *engineImpl) cleanFinished(ctx context.Context) error {
	jobs, err := e.storage.ClaimUncleaned(ctx, e.owner, e.lease, e.cfg.ClaimLimit)
	if err != nil {
		return err
	}
	for _, j := range jobs {
		if err := e.cleanJob(ctx, j); err != nil {
			e.log.Warn("Clean job objects failed, retrying later", "jobId", j.Id, "error", err)
		}
	}
	return nil
}

func (e *engineImpl) cleanJob(ctx context.Context, j entity.Job) error {
	objs, err := e.objects.ListReserved(ctx, j.Id)
	if err != nil {
		return err
	}
	for _, o := range objs {
		if err := e.deleter.Delete(ctx, o.Bucket, o.Path); err != nil {
			return fmt.Errorf("delete %s/%s: %w", o.Bucket, o.Path, err)
		}
		if err := e.objects.MarkObjectDeleted(ctx, o.Bucket, o.Path); err != nil {
			return err
		}
	}
	if _, err := e.storage.MarkCleaned(ctx, j.Id, e.owner); err != nil {
		return err
	}
	if len(objs) > 0 {
		e.log.Info("Deleted job objects", "jobId", j.Id, "count", len(objs))
	}
	return nil
}

func (e *engineImpl) purge(ctx context.Context) error {
	if e.cfg.TtlSeconds <= 0 {
		return nil
	}
	n, err := e.storage.Purge(ctx, e.now().Add(-time.Duration(e.cfg.TtlSeconds)*time.Second))
	if err == nil && n > 0 {
		e.log.Info("Purged old jobs", "count", n)
	}
	return err
}

// HousekeepingStep is periodic work of another part of the service that the
// job scheduler runs on every tick, after its own steps (fx group
// scheduler_steps). A step decides itself whether it has work to do.
type HousekeepingStep struct {
	Name string
	Run  func(context.Context) error
	// OnStop runs the step once more when the app stops.
	OnStop bool
}

// onStopTimeout bounds the steps run when the app stops.
const onStopTimeout = 5 * time.Second

// RunOnStop runs the housekeeping steps marked OnStop.
func (e *engineImpl) RunOnStop(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), onStopTimeout)
	defer cancel()
	for _, h := range e.steps {
		if !h.OnStop {
			continue
		}
		if err := h.Run(ctx); err != nil {
			e.log.Error("Housekeeping step failed on stop", "step", h.Name, "error", err)
		}
	}
}

// StartJobScheduler runs Engine.Tick periodically while the app runs, the
// first time at startup, and shuts the engine down when the app stops.
func StartJobScheduler(lc fx.Lifecycle, cfg *conf.Config, engine Engine) {
	interval := time.Duration(cfg.Job.SchedulerIntervalSeconds) * time.Second
	log := slog.With("service", "JobScheduler")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	lc.Append(fx.Hook{
		OnStart: func(context.Context) error {
			go func() {
				defer close(done)
				engine.Tick(ctx)
				ticker := time.NewTicker(interval)
				defer ticker.Stop()
				for {
					select {
					case <-ctx.Done():
						return
					case <-ticker.C:
						engine.Tick(ctx)
					}
				}
			}()
			log.Info("Job scheduler started", "interval", interval)
			return nil
		},
		OnStop: func(stopCtx context.Context) error {
			cancel()
			select {
			case <-done:
			case <-stopCtx.Done():
			}
			engine.RunOnStop(stopCtx)
			return engine.Shutdown(stopCtx)
		},
	})
}
