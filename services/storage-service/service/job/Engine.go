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

	"github.com/fikohc/memelo/storage-service/conf"
	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/storage"
	"github.com/google/uuid"
)

// RequestSender hands requests to the service that runs them, without
// waiting for them to run: responses arrive through the engine's
// HandleResponse (Kafka consumer). Send may be called again for the same
// request id.
type RequestSender interface {
	Send(ctx context.Context, req *entity.JobRequest) error
}

// ResultPublisher publishes the result of a finished job submitted with Reply.
type ResultPublisher interface {
	Publish(ctx context.Context, job *entity.Job) error
}

// NewJob is a job to submit. Its input is the caller's: a job never deletes it.
type NewJob struct {
	Job entity.Job
}

var ErrJobNotFound = storage.ErrJobNotFound

type Engine interface {
	// Submit stores a new job and starts it, idempotent by job id: for an
	// existing id nothing is changed and created is false; a finished job
	// with Reply publishes its result again.
	Submit(ctx context.Context, nj NewJob) (job *entity.Job, created bool, err error)
	Get(ctx context.Context, id uuid.UUID) (*entity.Job, error)
	// HandleResponse stores the response of a request and wakes its job.
	// Responses of unknown or answered requests are ignored.
	HandleResponse(ctx context.Context, requestId uuid.UUID, resp *entity.FfmpegResponse) error

	// Tick does one round of background work; see Scheduler.
	Tick(ctx context.Context)
	// RunOnStop runs the housekeeping steps marked OnStop, once.
	RunOnStop(ctx context.Context)
	// Shutdown stops running jobs and releases their leases.
	Shutdown(ctx context.Context) error
}

type engineImpl struct {
	storage  storage.JobStorage
	registry *Registry
	sender   RequestSender
	pub      ResultPublisher
	objects  storage.JobObjectStorage
	deleter  storage.ObjectDeleter
	steps    []HousekeepingStep
	cfg      *conf.JobConfig
	owner    string
	log      *slog.Logger

	lease          time.Duration
	backoff        time.Duration
	deadline       time.Duration
	requestTimeout time.Duration
	// now is replaced in tests.
	now func() time.Time

	slots  chan struct{}
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

func NewEngine(
	cfg *conf.Config,
	jobStorage storage.JobStorage,
	registry *Registry,
	sender RequestSender,
	pub ResultPublisher,
	objects storage.JobObjectStorage,
	deleter storage.ObjectDeleter,
	steps []HousekeepingStep,
) Engine {
	e := newEngine(cfg.Job, jobStorage, registry, sender, pub, objects, deleter)
	e.steps = steps
	return e
}

func newEngine(
	cfg *conf.JobConfig,
	jobStorage storage.JobStorage,
	registry *Registry,
	sender RequestSender,
	pub ResultPublisher,
	objects storage.JobObjectStorage,
	deleter storage.ObjectDeleter,
) *engineImpl {
	ctx, cancel := context.WithCancel(context.Background())
	return &engineImpl{
		storage:        jobStorage,
		registry:       registry,
		sender:         sender,
		pub:            pub,
		objects:        objects,
		deleter:        deleter,
		cfg:            cfg,
		owner:          newOwnerId(),
		log:            slog.With("service", "JobEngine"),
		lease:          time.Duration(cfg.LeaseSeconds) * time.Second,
		backoff:        time.Duration(cfg.RetryBackoffSeconds) * time.Second,
		deadline:       time.Duration(cfg.DeadlineSeconds) * time.Second,
		requestTimeout: time.Duration(cfg.RequestTimeoutSeconds) * time.Second,
		now:            time.Now,
		slots:          make(chan struct{}, max(cfg.MaxConcurrentJobs, 1)),
		ctx:            ctx,
		cancel:         cancel,
	}
}

// deadlineOf bounds every media job: each is one meme a caller waits for.
// An action job runs as long as its children take, so it has none.
func (e *engineImpl) deadlineOf(typ entity.JobType, now time.Time) *time.Time {
	if typ == entity.JobTypeAction || e.deadline <= 0 {
		return nil
	}
	deadline := now.Add(e.deadline)
	return &deadline
}

// newOwnerId identifies this process in job leases: the hostname (the pod name
// in k8s) plus a random suffix, so two processes on one host don't collide.
func newOwnerId() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "storage-service"
	}
	return host + "-" + uuid.NewString()[:8]
}

func (e *engineImpl) Submit(ctx context.Context, nj NewJob) (*entity.Job, bool, error) {
	j := nj.Job
	now := e.now()
	j.Status = entity.JobStatusNew
	j.RunAfter = now
	j.Deadline = e.deadlineOf(j.Type, now)

	stored, created, err := e.storage.Create(ctx, &j)
	if err != nil {
		return nil, false, err
	}
	if created {
		e.log.InfoContext(ctx, "Job submitted", "jobId", j.Id, "type", j.Type, "media", j.MediaType)
		e.kick(j.Id)
		return stored, true, nil
	}

	if nj.Job.Reply && stored.Status.Terminal() {
		// A repeated request for a finished job: answer it again.
		if _, err := e.storage.RequestReply(ctx, stored.Id); err != nil {
			return nil, false, err
		}
		e.publishReply(ctx, stored, "")
	}
	return stored, false, nil
}

func (e *engineImpl) Get(ctx context.Context, id uuid.UUID) (*entity.Job, error) {
	return e.storage.Get(ctx, id)
}

func (e *engineImpl) HandleResponse(ctx context.Context, requestId uuid.UUID, resp *entity.FfmpegResponse) error {
	jobId, ok, err := e.storage.Receive(ctx, requestId, resp)
	if err != nil {
		return err
	}
	if ok {
		e.kick(jobId)
	}
	return nil
}

// kick runs the job soon if a slot is free; otherwise the scheduler takes it.
func (e *engineImpl) kick(id uuid.UUID) {
	if e.ctx.Err() != nil {
		return
	}
	select {
	case e.slots <- struct{}{}:
	default:
		return
	}
	e.wg.Go(func() {
		defer func() { <-e.slots }()
		j, err := e.storage.TryLease(e.ctx, id, e.owner, e.lease)
		if err != nil {
			if e.ctx.Err() == nil {
				e.log.Error("Lease job failed", "jobId", id, "error", err)
			}
			return
		}
		if j != nil {
			e.run(j)
		}
	})
}

// run drives a leased job until it waits, fails an attempt, finishes, or
// loses its lease. A heartbeat renews the lease meanwhile.
func (e *engineImpl) run(j *entity.Job) {
	ctx, cancel := context.WithCancel(commonservice.WithJobScope(e.ctx, j.Id))
	defer cancel()
	log := e.log.With("jobId", j.Id, "type", j.Type, "media", j.MediaType)

	hbDone := make(chan struct{})
	go func() {
		defer close(hbDone)
		e.heartbeat(ctx, cancel, j.Id, log)
	}()
	defer func() {
		cancel()
		<-hbDone
	}()

	r := &runner{e: e, job: j, log: log}
	r.drive(ctx)
}

func (e *engineImpl) heartbeat(ctx context.Context, lost context.CancelFunc, id uuid.UUID, log *slog.Logger) {
	ticker := time.NewTicker(max(e.lease/3, 10*time.Millisecond))
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			ok, err := e.storage.ExtendLease(ctx, id, e.owner, e.lease)
			if err != nil {
				if ctx.Err() == nil {
					log.Warn("Extend lease failed", "error", err)
				}
				continue
			}
			if !ok {
				log.Warn("Job lease lost, stopping")
				lost()
				return
			}
		}
	}
}

// runner drives one leased job.
type runner struct {
	e   *engineImpl
	job *entity.Job
	log *slog.Logger
}

func (r *runner) jc() *JobContext {
	return &JobContext{Job: r.job, checkpoint: r.checkpoint}
}

func (r *runner) checkpoint(ctx context.Context, children []entity.Job) error {
	now := r.e.now()
	parent := r.job.Id
	for i := range children {
		c := &children[i]
		c.ParentId = &parent
		c.Status = entity.JobStatusNew
		c.RunAfter = now
		c.Deadline = r.e.deadlineOf(c.Type, now)
	}
	ok, err := r.e.storage.Write(ctx, storage.JobWrite{Job: r.job, Owner: r.e.owner, Children: children})
	if err != nil {
		return err
	}
	if !ok {
		return errLeaseLost
	}
	for _, c := range children {
		r.e.kick(c.Id)
	}
	return nil
}

var errLeaseLost = errors.New("job lease lost")

func (r *runner) drive(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			r.releaseAfterStop()
			return
		}
		j := r.job
		if j.Status.Terminal() {
			return
		}
		if j.Deadline != nil && r.e.now().After(*j.Deadline) {
			r.e.terminate(ctx, j, entity.JobStatusFailed, "deadline exceeded in status "+string(j.Status))
			return
		}

		st := r.e.registry.Lookup(j)
		if st == nil {
			r.e.terminate(ctx, j, entity.JobStatusFailed, fmt.Sprintf("no state for %s/%s/%s", j.Type, j.MediaType, j.Status))
			return
		}
		if !st.Applies(j) {
			r.log.InfoContext(ctx, "Status does not apply, skipped", "status", j.Status)
			// Persisted with the next write; a crash just skips it again.
			j.Status = r.e.registry.Next(j)
			j.Attempts, j.Error = 0, ""
			if j.Status.Terminal() {
				r.e.terminate(ctx, j, j.Status, "")
				return
			}
			continue
		}

		var cont bool
		switch s := st.(type) {
		case LocalState:
			cont = r.runLocal(ctx, s)
		case RemoteState:
			cont = r.runRemote(ctx, s)
		}
		if !cont {
			return
		}
	}
}

func (r *runner) runLocal(ctx context.Context, s LocalState) bool {
	r.log.InfoContext(ctx, "Running status", "status", r.job.Status)
	out, err := s.Run(ctx, r.jc())
	if err != nil {
		r.fail(ctx, err)
		return false
	}
	if out.wait {
		r.fail(ctx, Permanentf("local status %s asked to wait", r.job.Status))
		return false
	}
	return r.transition(ctx, out)
}

// transition moves the job to the outcome's status; false means stop driving.
func (r *runner) transition(ctx context.Context, out Outcome) bool {
	j := r.job
	next := out.next
	if next == "" {
		next = r.e.registry.Next(j)
	}
	if next.Terminal() {
		r.e.terminate(ctx, j, next, "")
		return false
	}
	prev := j.Status
	j.Status = next
	j.Attempts, j.Error = 0, ""
	ok, err := r.e.storage.Write(ctx, storage.JobWrite{Job: j, Owner: r.e.owner})
	if err != nil {
		j.Status = prev
		r.fail(ctx, err)
		return false
	}
	if !ok {
		r.log.Warn("Job lease lost before transition", "status", next)
		return false
	}
	r.log.InfoContext(ctx, "Job moved", "from", prev, "to", next)
	return true
}

// fail counts a failed attempt of the current status. The job is retried
// after a backoff, or fails once it is out of attempts or err is permanent.
// An error caused by stopping or by a lost lease is no attempt.
func (r *runner) fail(ctx context.Context, err error) {
	j := r.job
	if ctx.Err() != nil || errors.Is(err, errLeaseLost) {
		r.releaseAfterStop()
		return
	}
	j.Attempts++
	if isPermanent(err) || j.Attempts >= r.e.cfg.MaxAttempts {
		r.log.ErrorContext(ctx, "Job failed", "status", j.Status, "attempts", j.Attempts, "error", err)
		r.e.terminate(ctx, j, entity.JobStatusFailed, fmt.Sprintf("%s: %v", j.Status, err))
		return
	}

	backoff := r.e.backoff << (j.Attempts - 1)
	j.Error = err.Error()
	j.RunAfter = r.e.now().Add(backoff)
	r.log.WarnContext(ctx, "Job attempt failed, retrying", "status", j.Status, "attempt", j.Attempts, "backoff", backoff, "error", err)
	if _, errWrite := r.e.storage.Write(ctx, storage.JobWrite{Job: j, Owner: r.e.owner, Release: true}); errWrite != nil {
		r.log.ErrorContext(ctx, "Record failed attempt failed", "error", errWrite)
	}
}

// releaseAfterStop frees the lease of a job interrupted by a shutdown, so
// another pod takes it over at once. It fails harmlessly if the lease is lost.
func (r *runner) releaseAfterStop() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := r.e.storage.Release(ctx, r.job.Id, r.e.owner, r.job.Version, false, 0); err != nil {
		r.log.Warn("Release job after stop failed", "error", err)
	}
}

func requestId(jobId uuid.UUID, status entity.JobStatus, kind string, attempt int) uuid.UUID {
	return uuid.NewSHA1(jobId, fmt.Appendf(nil, "%s/%s/%d", status, kind, attempt))
}

func (r *runner) newRequest(kind string, attempt int, payload entity.FfmpegRequest) entity.JobRequest {
	return entity.JobRequest{
		Id:      requestId(r.job.Id, r.job.Status, kind, attempt),
		JobId:   r.job.Id,
		Status:  r.job.Status,
		Kind:    kind,
		Attempt: attempt,
		State:   entity.JobRequestPending,
		Payload: payload,
	}
}

// runRemote sends the status' requests, applies the responses that arrived,
// and moves on once none is outstanding. While some are, the lease is
// released and the job waits for a response to wake it.
func (r *runner) runRemote(ctx context.Context, s RemoteState) bool {
	for {
		// The wake-up counter is read before the requests: a response stored
		// after this read makes the release below fail, so it isn't missed.
		fresh, err := r.e.storage.GetOwned(ctx, r.job.Id, r.e.owner)
		if err != nil {
			r.fail(ctx, err)
			return false
		}
		if fresh == nil || fresh.Version != r.job.Version {
			r.log.Warn("Job lease lost while waiting")
			return false
		}
		r.job.WakeSeq = fresh.WakeSeq

		reqs, err := r.e.storage.ListRequests(ctx, r.job.Id)
		if err != nil {
			r.fail(ctx, err)
			return false
		}

		var mine []entity.JobRequest
		for _, req := range reqs {
			if req.Status == r.job.Status {
				mine = append(mine, req)
			}
		}

		if len(mine) == 0 {
			out, err := s.Send(ctx, r.jc())
			if err != nil {
				r.fail(ctx, err)
				return false
			}
			if len(out) == 0 {
				return r.remoteDone(ctx, s)
			}
			newReqs := make([]entity.JobRequest, 0, len(out))
			for _, o := range out {
				newReqs = append(newReqs, r.newRequest(o.Kind, 1, o.Payload))
			}
			if !r.writeRequests(ctx, newReqs, nil) {
				return false
			}
			r.log.InfoContext(ctx, "Requests sent", "status", r.job.Status, "count", len(newReqs))
			continue
		}

		states := map[uuid.UUID]entity.JobRequestState{}
		var retries []entity.JobRequest
		for i := range reqs {
			req := &reqs[i]
			if req.State != entity.JobRequestReceived {
				continue
			}
			if req.Status != r.job.Status {
				// The job moved on or was retried since this request was sent.
				states[req.Id] = entity.JobRequestIgnored
				continue
			}
			if req.Response == nil || !req.Response.Ok() {
				reason := "no response"
				if req.Response != nil {
					reason = fmt.Sprintf("%s: %s", req.Response.State, req.Response.Error)
				}
				if req.Attempt >= r.e.cfg.MaxRequestAttempts {
					r.e.terminate(ctx, r.job, entity.JobStatusFailed,
						fmt.Sprintf("%s: %s request failed after %d attempts: %s", r.job.Status, req.Kind, req.Attempt, reason))
					return false
				}
				r.log.WarnContext(ctx, "Request failed, retrying", "kind", req.Kind, "attempt", req.Attempt, "reason", reason)
				states[req.Id] = entity.JobRequestIgnored
				retries = append(retries, r.newRequest(req.Kind, req.Attempt+1, req.Payload))
				continue
			}
			if err := s.OnResponse(ctx, r.jc(), req); err != nil {
				r.fail(ctx, err)
				return false
			}
			states[req.Id] = entity.JobRequestApplied
		}
		if len(states) > 0 {
			if !r.writeRequests(ctx, retries, states) {
				return false
			}
			continue
		}

		for _, req := range mine {
			if req.State == entity.JobRequestPending || req.State == entity.JobRequestSent {
				return r.waitForWakeUp(ctx)
			}
		}
		return r.remoteDone(ctx, s)
	}
}

// writeRequests persists the job's data with new and updated requests, then
// sends the new ones. A failed send leaves its request pending for the scheduler.
func (r *runner) writeRequests(ctx context.Context, newReqs []entity.JobRequest, states map[uuid.UUID]entity.JobRequestState) bool {
	ok, err := r.e.storage.Write(ctx, storage.JobWrite{Job: r.job, Owner: r.e.owner, NewRequests: newReqs, RequestStates: states})
	if err != nil {
		r.fail(ctx, err)
		return false
	}
	if !ok {
		r.log.Warn("Job lease lost before writing requests")
		return false
	}
	r.e.send(ctx, newReqs)
	return true
}

func (e *engineImpl) send(ctx context.Context, reqs []entity.JobRequest) {
	var sent []uuid.UUID
	for i := range reqs {
		if err := e.sender.Send(ctx, &reqs[i]); err != nil {
			e.log.Warn("Send request failed, it is sent again later", "requestId", reqs[i].Id, "jobId", reqs[i].JobId, "error", err)
			continue
		}
		sent = append(sent, reqs[i].Id)
	}
	if err := e.storage.MarkSent(context.WithoutCancel(ctx), sent, e.now().Add(e.requestTimeout)); err != nil {
		e.log.Warn("Mark requests sent failed", "error", err)
	}
}

func (r *runner) remoteDone(ctx context.Context, s RemoteState) bool {
	out, err := s.Done(ctx, r.jc())
	if err != nil {
		r.fail(ctx, err)
		return false
	}
	if out.wait {
		return r.waitForWakeUp(ctx)
	}
	return r.transition(ctx, out)
}

// waitForWakeUp releases the lease and leaves the job waiting. If the job
// was woken up meanwhile, it keeps the lease and the caller goes on (true).
func (r *runner) waitForWakeUp(ctx context.Context) bool {
	ok, err := r.e.storage.Release(ctx, r.job.Id, r.e.owner, r.job.Version, true, r.job.WakeSeq)
	if err != nil {
		r.fail(ctx, err)
		return false
	}
	if ok {
		r.log.InfoContext(ctx, "Job waiting", "status", r.job.Status)
		return false
	}
	// Either a wake-up arrived (go on) or the lease is lost (the reload says).
	return true
}

// terminate finishes the job with status: it releases the lease, hands media
// objects over on DONE, wakes the parent, and publishes the result.
func (e *engineImpl) terminate(ctx context.Context, j *entity.Job, status entity.JobStatus, errMsg string) {
	// Finishing must survive a shutdown that started meanwhile.
	ctx = context.WithoutCancel(ctx)
	log := e.log.With("jobId", j.Id)

	reqs, err := e.storage.ListRequests(ctx, j.Id)
	if err != nil {
		log.Error("Finish job failed", "error", err)
		return
	}
	states := map[uuid.UUID]entity.JobRequestState{}
	for _, req := range reqs {
		switch req.State {
		case entity.JobRequestPending, entity.JobRequestSent, entity.JobRequestReceived:
			states[req.Id] = entity.JobRequestIgnored
		}
	}

	prev := j.Status
	j.Status = status
	j.Error = errMsg
	j.Cleaned = false
	ok, err := e.storage.Write(ctx, storage.JobWrite{
		Job:           j,
		Owner:         e.owner,
		Release:       true,
		RequestStates: states,
		ReleaseMedia:  status == entity.JobStatusDone,
		WakeParent:    j.ParentId != nil,
	})
	if err != nil || !ok {
		j.Status = prev
		log.Error("Finish job failed", "status", status, "leaseLost", !ok, "error", err)
		return
	}
	log.Info("Job finished", "status", status, "error", errMsg)
	if j.ParentId != nil {
		e.kick(*j.ParentId)
	}

	if j.Reply {
		e.publishReply(ctx, j, "")
	}
}

// publishReply publishes a finished job's result and records it. owner is
// the lease the caller holds on the finished job, if any; it is released
// after a failed publish, so the job's cleanup isn't held up.
func (e *engineImpl) publishReply(ctx context.Context, j *entity.Job, owner string) {
	if err := e.pub.Publish(ctx, j); err != nil {
		e.log.Warn("Publish job result failed, it is published again later", "jobId", j.Id, "error", err)
		if owner != "" {
			if _, err := e.storage.Release(ctx, j.Id, owner, j.Version, false, 0); err != nil {
				e.log.Warn("Release job after failed publish failed", "jobId", j.Id, "error", err)
			}
		}
		return
	}
	if owner == "" {
		owner = e.owner
	}
	if _, err := e.storage.MarkReplySent(ctx, j.Id, owner); err != nil {
		e.log.Warn("Mark job result published failed", "jobId", j.Id, "error", err)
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
		e.log.Warn("Jobs did not stop before shutdown timeout")
	}
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return e.storage.ReleaseOwned(releaseCtx, e.owner)
}
