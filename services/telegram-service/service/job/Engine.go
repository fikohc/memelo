package job

import (
	"context"
	"errors"
	"fmt"
	commonservice "github.com/fikohc/memelo/common/service"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/fikohc/memelo/telegram-service/entity"
	"github.com/fikohc/memelo/telegram-service/storage"
	"github.com/google/uuid"
)

var ErrJobNotFound = storage.ErrJobNotFound

// RequestSender sends the outstanding request of a job (RequestId,
// RequestKind) to its service. Sending twice is harmless: the request id is
// the job id at the other service.
type RequestSender interface {
	Send(ctx context.Context, j *entity.Job) error
}

// Progress shows the state of a job to the user.
type Progress interface {
	// Text is what the job's progress message shows in its current state.
	Text(j *entity.Job) (text string, parseMode string)
	// Show puts text in the job's progress message. Best-effort: failures
	// are logged by the implementation and never fail the job.
	Show(ctx context.Context, j *entity.Job, text string, parseMode string)
}

type Config struct {
	Lease       time.Duration
	MaxAttempts int
	// Backoff is the delay before the first retry; it doubles per attempt.
	Backoff time.Duration
	// Deadline is how long a job may take in all before it is FAILED.
	Deadline time.Duration
	// UnsentAfter re-sends a request that is still unsent after it (the
	// sending pod died); ResendAfter re-sends an unanswered one.
	UnsentAfter time.Duration
	ResendAfter time.Duration
	// Retention keeps finished jobs before they are purged.
	Retention time.Duration
	// Workers is how many jobs a pod runs at once.
	Workers int
}

type Engine interface {
	// Submit stores a new job and starts it, idempotent by job id: for an
	// existing id nothing is changed and created is false.
	Submit(ctx context.Context, j *entity.Job) (stored *entity.Job, created bool, err error)
	Get(ctx context.Context, id uuid.UUID) (*entity.Job, error)
	// HandleResponse stores the response of a request and starts its job.
	// Responses of unknown or answered requests are ignored.
	HandleResponse(ctx context.Context, requestId uuid.UUID, resp *entity.JobResponse) error
	// Tick does one round of background work: due jobs, overdue jobs,
	// re-sends and the purge.
	Tick(ctx context.Context)
	// Shutdown stops running jobs and releases their leases.
	Shutdown(ctx context.Context) error
}

const (
	claimBatch   = 20
	purgeEvery   = time.Hour
	shutdownWait = 10 * time.Second
)

type engineImpl struct {
	storage  storage.JobStorage
	registry *Registry
	sender   RequestSender
	progress Progress
	objects  storage.JobObjectStorage
	s3       storage.TmpDataServiceS3OperationsAdapter
	cfg      Config
	owner    string
	log      *slog.Logger
	now      func() time.Time

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu        sync.Mutex
	running   map[uuid.UUID]bool
	lastPurge time.Time
}

func NewEngine(
	st storage.JobStorage,
	registry *Registry,
	sender RequestSender,
	progress Progress,
	objects storage.JobObjectStorage,
	s3 storage.TmpDataServiceS3OperationsAdapter,
	cfg Config,
) Engine {
	host, _ := os.Hostname()
	ctx, cancel := context.WithCancel(context.Background())
	return &engineImpl{
		storage:  st,
		registry: registry,
		sender:   sender,
		progress: progress,
		objects:  objects,
		s3:       s3,
		cfg:      cfg,
		owner:    fmt.Sprintf("%s-%s", host, uuid.NewString()[:8]),
		log:      slog.With("service", "TelegramJobEngine"),
		now:      time.Now,
		ctx:      ctx,
		cancel:   cancel,
		running:  map[uuid.UUID]bool{},
	}
}

// RequestId is the id of the request a job sends in status at attempt: the
// same for a re-send, new for a retry.
func RequestId(jobId uuid.UUID, status entity.JobStatus, attempt int) uuid.UUID {
	return uuid.NewSHA1(jobId, fmt.Appendf(nil, "%s:%d", status, attempt))
}

func (e *engineImpl) Submit(ctx context.Context, j *entity.Job) (*entity.Job, bool, error) {
	now := e.now()
	deadline := now.Add(e.cfg.Deadline)
	j.Status = entity.JobStatusNew
	j.RunAfter = now
	j.Deadline = &deadline

	stored, created, err := e.storage.Create(ctx, j)
	if err != nil {
		return nil, false, err
	}
	if created {
		e.log.InfoContext(ctx, "Job submitted", "jobId", j.Id, "source", j.Source, "media", j.MediaType)
		e.kick(j.Id)
	}
	return stored, created, nil
}

func (e *engineImpl) Get(ctx context.Context, id uuid.UUID) (*entity.Job, error) {
	return e.storage.Get(ctx, id)
}

func (e *engineImpl) HandleResponse(ctx context.Context, requestId uuid.UUID, resp *entity.JobResponse) error {
	jobId, ok, err := e.storage.Receive(ctx, requestId, resp)
	if err != nil {
		return err
	}
	if ok {
		e.log.InfoContext(ctx, "Response received", "jobId", jobId, "requestId", requestId, "state", resp.State)
		e.kick(jobId)
	}
	return nil
}

// kick starts a job on this pod if a worker is free; otherwise the scheduler
// claims it later.
func (e *engineImpl) kick(id uuid.UUID) {
	if !e.reserve(id) {
		return
	}
	e.wg.Go(func() {
		defer e.unreserve(id)
		j, err := e.storage.TryLease(e.ctx, id, e.owner, e.cfg.Lease)
		if err != nil {
			e.log.Error("Lease job failed", "jobId", id, "error", err)
			return
		}
		if j != nil {
			e.run(j)
		}
	})
}

// start runs a job this pod leased already.
func (e *engineImpl) start(j *entity.Job) {
	if !e.reserve(j.Id) {
		// A kick reserved it: its TryLease takes over the lease this claim took.
		return
	}
	e.wg.Go(func() {
		defer e.unreserve(j.Id)
		e.run(j)
	})
}

func (e *engineImpl) reserve(id uuid.UUID) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.ctx.Err() != nil || e.running[id] || len(e.running) >= e.cfg.Workers {
		return false
	}
	e.running[id] = true
	return true
}

func (e *engineImpl) unreserve(id uuid.UUID) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.running, id)
}

func (e *engineImpl) freeWorkers() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.cfg.Workers - len(e.running)
}

// run runs a leased job's states until it waits, fails an attempt, finishes
// or loses its lease.
func (e *engineImpl) run(j *entity.Job) {
	// Temp data the states create belongs to the job (commonservice.WithJobScope).
	ctx, cancel := context.WithCancel(commonservice.WithJobScope(e.ctx, j.Id))
	defer cancel()
	stopHeartbeat := e.heartbeat(ctx, cancel, j.Id)
	defer stopHeartbeat()
	log := e.log.With("jobId", j.Id, "source", j.Source)

	for {
		state, err := e.registry.lookup(j)
		if err != nil {
			e.fail(ctx, j, err.Error())
			return
		}

		var out Outcome
		switch s := state.(type) {
		case LocalState:
			out, err = s.Run(ctx, j)
		case RemoteState:
			if j.RequestId == nil || j.Response == nil {
				e.await(ctx, j, s)
				return
			}
			out, err = s.OnResponse(ctx, j, j.Response)
		}
		if ctx.Err() != nil {
			// Shutdown or lost lease: the next holder runs the state again.
			log.Warn("Job interrupted", "status", j.Status)
			return
		}
		if err != nil {
			e.retryOrFail(ctx, j, err)
			return
		}

		to := out.to
		if out.kind == outcomeNext {
			if to, err = next(j.Status); err != nil {
				e.fail(ctx, j, err.Error())
				return
			}
		}
		if !e.transition(ctx, j, to) || to.Terminal() {
			return
		}
	}
}

// heartbeat extends the lease every lease/3 and cancels the run when it is lost.
func (e *engineImpl) heartbeat(ctx context.Context, cancel context.CancelFunc, id uuid.UUID) func() {
	done := make(chan struct{})
	go func() {
		t := time.NewTicker(e.cfg.Lease / 3)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				ok, err := e.storage.ExtendLease(ctx, id, e.owner, e.cfg.Lease)
				if err != nil || !ok {
					e.log.Warn("Lease lost, stopping job", "jobId", id, "error", err)
					cancel()
					return
				}
			}
		}
	}()
	return func() { close(done) }
}

// await stores the request of a remote state, releases the job to wait for
// the response and sends the request. A send that fails is re-sent by the
// scheduler.
func (e *engineImpl) await(ctx context.Context, j *entity.Job, s RemoteState) {
	id := RequestId(j.Id, j.Status, j.Attempts)
	j.RequestId, j.RequestKind = &id, s.Kind()
	if !e.write(ctx, storage.JobWrite{Job: j, Owner: e.owner, NewRequest: true, Release: true}) {
		return
	}
	if err := e.sender.Send(ctx, j); err != nil {
		e.log.WarnContext(ctx, "Send request failed, leaving it to the scheduler", "jobId", j.Id, "requestId", id, "error", err)
		return
	}
	if err := e.storage.MarkSent(ctx, id); err != nil {
		e.log.WarnContext(ctx, "Mark request sent failed", "jobId", j.Id, "requestId", id, "error", err)
	}
	e.log.InfoContext(ctx, "Request sent", "jobId", j.Id, "status", j.Status, "kind", j.RequestKind, "requestId", id)
}

// transition moves the job to status; it keeps the lease unless the job is
// finished. False means the lease was lost.
func (e *engineImpl) transition(ctx context.Context, j *entity.Job, status entity.JobStatus) bool {
	j.Status = status
	j.Attempts = 0
	j.RunAfter = e.now()
	if status != entity.JobStatusFailed {
		j.Error = ""
	}
	terminal := status.Terminal()
	if !e.write(ctx, storage.JobWrite{Job: j, Owner: e.owner, ClearRequest: true, Release: terminal}) {
		return false
	}
	if terminal {
		e.log.InfoContext(ctx, "Job finished", "jobId", j.Id, "status", status, "memeId", j.MemeId, "error", j.Error)
	}
	return true
}

func (e *engineImpl) retryOrFail(ctx context.Context, j *entity.Job, err error) {
	if isPermanent(err) || j.Attempts+1 >= e.cfg.MaxAttempts {
		e.log.ErrorContext(ctx, "Job failed", "jobId", j.Id, "status", j.Status, "attempts", j.Attempts+1, "error", err)
		e.fail(ctx, j, err.Error())
		return
	}
	j.Attempts++
	backoff := e.cfg.Backoff << (j.Attempts - 1)
	j.Error = err.Error()
	j.RunAfter = e.now().Add(backoff)
	e.log.WarnContext(ctx, "Job attempt failed, retrying", "jobId", j.Id, "status", j.Status, "attempt", j.Attempts, "backoff", backoff, "error", err)
	e.write(ctx, storage.JobWrite{Job: j, Owner: e.owner, Release: true})
}

func (e *engineImpl) fail(ctx context.Context, j *entity.Job, reason string) {
	j.Error = reason
	e.transition(ctx, j, entity.JobStatusFailed)
}

// write applies a fenced write and shows the job's new state to the user if
// its text changed. False means nothing was written.
func (e *engineImpl) write(ctx context.Context, w storage.JobWrite) bool {
	text, parseMode := e.progress.Text(w.Job)
	changed := text != w.Job.ProgressText
	w.Job.ProgressText = text

	ok, err := e.storage.Write(ctx, w)
	if err != nil {
		e.log.ErrorContext(ctx, "Job write failed", "jobId", w.Job.Id, "status", w.Job.Status, "error", err)
		return false
	}
	if !ok {
		e.log.WarnContext(ctx, "Job write rejected: lease lost", "jobId", w.Job.Id, "status", w.Job.Status)
		return false
	}
	if changed {
		e.progress.Show(ctx, w.Job, text, parseMode)
	}
	return true
}

func (e *engineImpl) Tick(ctx context.Context) {
	if e.ctx.Err() != nil {
		return
	}
	e.failOverdue(ctx)
	e.resend(ctx)
	e.claimRunnable(ctx)
	e.cleanFinished(ctx)
	e.purge(ctx)
}

func (e *engineImpl) failOverdue(ctx context.Context) {
	jobs, err := e.storage.ClaimOverdue(ctx, e.owner, e.cfg.Lease, claimBatch)
	if err != nil {
		e.log.ErrorContext(ctx, "Claim overdue jobs failed", "error", err)
		return
	}
	for i := range jobs {
		j := &jobs[i]
		e.log.WarnContext(ctx, "Job overdue", "jobId", j.Id, "status", j.Status, "deadline", j.Deadline)
		e.fail(ctx, j, fmt.Sprintf("timed out in %s", j.Status))
	}
}

func (e *engineImpl) resend(ctx context.Context) {
	now := e.now()
	jobs, err := e.storage.ClaimResends(ctx, now.Add(-e.cfg.UnsentAfter), now.Add(-e.cfg.ResendAfter), claimBatch)
	if err != nil {
		e.log.ErrorContext(ctx, "Claim re-sends failed", "error", err)
		return
	}
	for i := range jobs {
		j := &jobs[i]
		if err := e.sender.Send(ctx, j); err != nil {
			// Marked sent already: tried again after ResendAfter.
			e.log.WarnContext(ctx, "Re-send request failed", "jobId", j.Id, "requestId", j.RequestId, "error", err)
			continue
		}
		e.log.InfoContext(ctx, "Request re-sent", "jobId", j.Id, "status", j.Status, "requestId", j.RequestId)
	}
}

func (e *engineImpl) claimRunnable(ctx context.Context) {
	free := e.freeWorkers()
	if free <= 0 {
		return
	}
	jobs, err := e.storage.ClaimRunnable(ctx, e.owner, e.cfg.Lease, min(free, claimBatch))
	if err != nil {
		e.log.ErrorContext(ctx, "Claim runnable jobs failed", "error", err)
		return
	}
	for i := range jobs {
		e.start(&jobs[i])
	}
}

// cleanFinished deletes the objects finished jobs own (their upload; all
// internal) and marks the jobs cleaned. On an error the lease lapses and a
// later tick retries what is left.
func (e *engineImpl) cleanFinished(ctx context.Context) {
	ids, err := e.storage.ClaimUncleaned(ctx, e.owner, e.cfg.Lease, claimBatch)
	if err != nil {
		e.log.ErrorContext(ctx, "Claim uncleaned jobs failed", "error", err)
		return
	}
	for _, id := range ids {
		n, err := commonservice.CleanJobObjects(ctx, e.objects, e.s3, id, true)
		if err != nil {
			e.log.WarnContext(ctx, "Delete job objects failed", "jobId", id, "error", err)
			continue
		}
		if _, err := e.storage.FinishCleanup(ctx, id, e.owner); err != nil {
			e.log.ErrorContext(ctx, "Finish job cleanup failed", "jobId", id, "error", err)
			continue
		}
		if n > 0 {
			e.log.InfoContext(ctx, "Deleted job objects", "jobId", id, "count", n)
		}
	}
}

func (e *engineImpl) purge(ctx context.Context) {
	e.mu.Lock()
	due := e.now().Sub(e.lastPurge) >= purgeEvery
	if due {
		e.lastPurge = e.now()
	}
	e.mu.Unlock()
	if !due {
		return
	}
	n, err := e.storage.Purge(ctx, e.now().Add(-e.cfg.Retention))
	if err != nil {
		e.log.ErrorContext(ctx, "Purge jobs failed", "error", err)
		return
	}
	if n > 0 {
		e.log.InfoContext(ctx, "Purged finished jobs", "count", n)
	}
}

func (e *engineImpl) Shutdown(ctx context.Context) error {
	e.cancel()
	done := make(chan struct{})
	go func() {
		e.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	case <-time.After(shutdownWait):
		e.log.Warn("Jobs did not stop before the shutdown timeout")
	}
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := e.storage.ReleaseOwned(releaseCtx, e.owner); err != nil && !errors.Is(err, context.Canceled) {
		return fmt.Errorf("release leases: %w", err)
	}
	return nil
}
