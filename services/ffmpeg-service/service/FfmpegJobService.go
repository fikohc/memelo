package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fikohc/memelo/common/helper"
	commonservice "github.com/fikohc/memelo/common/service"
	"github.com/fikohc/memelo/common/temp"
	"github.com/fikohc/memelo/ffmpeg-service/conf"
	"github.com/fikohc/memelo/ffmpeg-service/entity"
	"github.com/fikohc/memelo/ffmpeg-service/ffmpeg"
	ffmpegstorage "github.com/fikohc/memelo/ffmpeg-service/storage"
	"github.com/google/uuid"
)

var ErrJobNotFound = ffmpegstorage.ErrJobNotFound

// Causes of a cancelled job context, besides service shutdown.
var (
	errJobTimeout = errors.New("job timed out")
	errLeaseLost  = errors.New("job lease lost")
)

// cleanupBatchSize caps how many expired jobs one CleanExpiredJobs call cleans.
const cleanupBatchSize = 100

// replyBatchSize caps how many results one PublishPendingReplies call publishes.
const replyBatchSize = 100

// finishTimeout bounds the DB and S3 writes that record or discard a job
// result; they run even when the job context was cancelled.
const finishTimeout = 10 * time.Second

type FfmpegJobService interface {
	CreateJob(ctx context.Context, req entity.JobRequest) (uuid.UUID, error)
	GetJob(ctx context.Context, jobId uuid.UUID) (*entity.FfmpegJob, error)
	// ResumeJobs claims up to limit unfinished jobs with a free lease, but no
	// more than this pod has free slots for, and runs them; a job out of
	// attempts is failed instead.
	ResumeJobs(ctx context.Context, limit int) (int, error)
	// CleanExpiredJobs deletes the S3 objects of jobs past their TTL and marks them cleaned.
	CleanExpiredJobs(ctx context.Context) (int, error)
	// Shutdown stops the running jobs and releases their leases, so other pods take them over.
	Shutdown(ctx context.Context) error

	// SubmitIdempotent creates a job with the caller's id that publishes its
	// result once finished, and starts it if this pod has a free slot; other
	// pods pick it up otherwise. If a job with that id exists, no job is
	// created and a finished job publishes its result again. created reports
	// whether a new job was made.
	SubmitIdempotent(ctx context.Context, id uuid.UUID, req entity.JobRequest) (created bool, err error)
	// PublishPendingReplies publishes the results of finished jobs that were
	// not published yet, e.g. because Kafka was down or the pod crashed.
	PublishPendingReplies(ctx context.Context) (int, error)
}

// actionFunc runs the ffmpeg action of a job and uploads its outputs. It
// returns the result and the S3 paths of all outputs; on error, nothing it
// uploaded is left behind.
type actionFunc func(ctx context.Context, job *entity.FfmpegJob) (entity.JobResult, []string, error)

type ffmpegJobServiceImpl struct {
	tmpDataService commonservice.TmpDataService
	s3             ffmpegstorage.TmpDataServiceS3OperationsAdapter
	jobStorage     ffmpegstorage.FfmpegJobStorage
	ffmpegCfg      *conf.FfmpegConfig
	publisher      JobResultPublisher
	// action is runAction; tests replace it.
	action actionFunc
	owner  string
	jobTTL time.Duration
	lease  time.Duration
	// jobTimeout bounds one run of a job; the heartbeat would otherwise keep a
	// hung ffmpeg leased forever.
	jobTimeout time.Duration
	// maxAttempts bounds how often a job is run, so a job that crashes its pod
	// is not retried forever.
	maxAttempts int
	// slots caps how many jobs run ffmpeg at once in this pod.
	slots chan struct{}
	// active counts the started jobs, running or waiting for a slot.
	active atomic.Int32
	// runCtx is cancelled on Shutdown to stop the running jobs.
	runCtx    context.Context
	cancelRun context.CancelFunc
	running   sync.WaitGroup
	log       *slog.Logger
}

func (s *ffmpegJobServiceImpl) CreateJob(ctx context.Context, req entity.JobRequest) (uuid.UUID, error) {
	ttlSeconds := resolveTtlSeconds(req.RetentionSeconds, s.jobTTL)
	job, err := s.jobStorage.CreateLeased(ctx, req, ttlSeconds, s.owner, s.lease)
	if err != nil {
		return uuid.Nil, fmt.Errorf("create job: %w", err)
	}

	s.startJob(job)
	return job.Id, nil
}

func (s *ffmpegJobServiceImpl) SubmitIdempotent(ctx context.Context, id uuid.UUID, req entity.JobRequest) (bool, error) {
	ttlSeconds := resolveTtlSeconds(req.RetentionSeconds, s.jobTTL)
	job, created, err := s.jobStorage.CreatePendingIdempotent(ctx, id, req, ttlSeconds)
	if err != nil {
		return false, fmt.Errorf("create job: %w", err)
	}

	if created {
		// The job is in the table already: if this pod is busy or the claim
		// fails, the scheduler of some pod starts it later.
		if _, err := s.ResumeJobs(ctx, 1); err != nil {
			s.log.Warn("Start submitted job failed, leaving it to the scheduler", "jobId", id, "error", err)
		}
		return true, nil
	}

	if job.Status == entity.JobStatusCreated {
		s.log.Info("Duplicate submit of an unfinished job, ignoring it", "jobId", id)
		return false, nil
	}

	s.log.Info("Duplicate submit of a finished job, publishing its result again", "jobId", id, "status", job.Status)
	if _, err := s.jobStorage.RequestReply(ctx, id); err != nil {
		return false, fmt.Errorf("request reply: %w", err)
	}
	s.publishReply(ctx, id)
	return false, nil
}

func (s *ffmpegJobServiceImpl) PublishPendingReplies(ctx context.Context) (int, error) {
	jobs, err := s.jobStorage.ClaimPendingReplies(ctx, s.owner, s.lease, replyBatchSize)
	if err != nil {
		return 0, fmt.Errorf("claim pending replies: %w", err)
	}

	sent := 0
	for i := range jobs {
		if s.sendReply(ctx, &jobs[i]) {
			sent++
		}
	}
	return sent, nil
}

// publishReply publishes the result of a finished job if it was submitted via
// Kafka. On failure the result stays pending and the scheduler retries it.
func (s *ffmpegJobServiceImpl) publishReply(ctx context.Context, jobId uuid.UUID) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishTimeout)
	defer cancel()

	job, err := s.jobStorage.Get(ctx, jobId)
	if err != nil {
		s.log.Error("Load job for reply failed", "jobId", jobId, "error", err)
		return
	}
	if !job.Reply || job.ReplySentAt != nil || job.Status == entity.JobStatusCreated {
		return
	}
	s.sendReply(ctx, job)
}

// sendReply publishes the result of a finished job and records it as sent.
func (s *ffmpegJobServiceImpl) sendReply(ctx context.Context, job *entity.FfmpegJob) bool {
	if err := s.publisher.Publish(ctx, job); err != nil {
		s.log.Error("Publish job result failed, will retry", "jobId", job.Id, "error", err)
		return false
	}
	if _, err := s.jobStorage.MarkReplySent(ctx, job.Id, s.owner); err != nil {
		// The result is published again later; receivers dedupe by job id.
		s.log.Error("Mark job result sent failed", "jobId", job.Id, "error", err)
		return false
	}
	s.log.Info("Published job result", "jobId", job.Id, "status", job.Status)
	return true
}

func (s *ffmpegJobServiceImpl) GetJob(ctx context.Context, jobId uuid.UUID) (*entity.FfmpegJob, error) {
	return s.jobStorage.Get(ctx, jobId)
}

func (s *ffmpegJobServiceImpl) ResumeJobs(ctx context.Context, limit int) (int, error) {
	// A busy pod leaves the jobs to pods with free slots.
	limit = min(limit, cap(s.slots)-int(s.active.Load()))
	if limit <= 0 {
		return 0, nil
	}

	jobs, err := s.jobStorage.ClaimCreated(ctx, s.owner, s.lease, limit)
	if err != nil {
		return 0, fmt.Errorf("claim created jobs: %w", err)
	}

	resumed := 0
	for i := range jobs {
		if jobs[i].Attempts > s.maxAttempts {
			s.failExhausted(ctx, &jobs[i])
			continue
		}
		s.log.Info("Resuming job", "jobId", jobs[i].Id, "startDate", jobs[i].StartDate, "attempt", jobs[i].Attempts)
		s.startJob(&jobs[i])
		resumed++
	}
	return resumed, nil
}

// failExhausted fails a claimed job that already used up its attempts.
func (s *ffmpegJobServiceImpl) failExhausted(ctx context.Context, job *entity.FfmpegJob) {
	errMsg := fmt.Sprintf("gave up after %d attempts", s.maxAttempts)
	s.log.Error("Job out of attempts, failing it", "jobId", job.Id, "attempts", s.maxAttempts)
	ok, err := s.jobStorage.Fail(ctx, job.Id, s.owner, errMsg)
	if err != nil {
		s.log.Error("Record job failure failed", "jobId", job.Id, "error", err)
		return
	}
	if ok && job.Reply {
		s.publishReply(ctx, job.Id)
	}
}

func (s *ffmpegJobServiceImpl) CleanExpiredJobs(ctx context.Context) (int, error) {
	jobs, err := s.jobStorage.ClaimExpired(ctx, s.owner, s.lease, cleanupBatchSize)
	if err != nil {
		return 0, fmt.Errorf("claim expired jobs: %w", err)
	}

	cleaned := 0
	for _, job := range jobs {
		if err := s.deleteObjects(ctx, job.S3Ids); err != nil {
			// The lease lapses and a later run retries the job.
			s.log.Error("Clean expired job failed", "jobId", job.Id, "error", err)
			continue
		}

		ok, err := s.jobStorage.MarkCleaned(ctx, job.Id, s.owner)
		if err != nil {
			s.log.Error("Mark job cleaned failed", "jobId", job.Id, "error", err)
			continue
		}
		if ok {
			cleaned++
			s.log.Info("Cleaned up expired job", "jobId", job.Id, "s3Ids", job.S3Ids)
		}
	}
	return cleaned, nil
}

func (s *ffmpegJobServiceImpl) Shutdown(ctx context.Context) error {
	s.cancelRun()

	done := make(chan struct{})
	go func() {
		s.running.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		s.log.Warn("Running jobs did not stop before shutdown timeout")
	}

	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishTimeout)
	defer cancel()
	if err := s.jobStorage.ReleaseOwned(releaseCtx, s.owner); err != nil {
		return fmt.Errorf("release job leases: %w", err)
	}
	return nil
}

func (s *ffmpegJobServiceImpl) startJob(job *entity.FfmpegJob) {
	s.active.Add(1)
	s.running.Add(1)
	go func() {
		defer s.running.Done()
		defer s.active.Add(-1)
		s.runJob(job)
	}()
}

// runJob runs the action of a job this pod holds the lease of and records the
// result. If the pod shuts down or loses the lease, the job is left unfinished
// for the next lease holder; if it times out, it fails.
func (s *ffmpegJobServiceImpl) runJob(job *entity.FfmpegJob) {
	log := s.log.With("jobId", job.Id, "action", job.Action)
	leaseCtx, cancelLease := context.WithCancelCause(s.runCtx)
	defer cancelLease(nil)
	go s.heartbeat(leaseCtx, cancelLease, job.Id)

	// The job keeps its lease while it waits for a free slot.
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	case <-leaseCtx.Done():
		log.Warn("Job interrupted before it started, leaving it to the next lease holder", "cause", context.Cause(leaseCtx))
		return
	}

	ctx, cancel := context.WithTimeoutCause(leaseCtx, s.jobTimeout, errJobTimeout)
	defer cancel()

	result, s3Ids, err := s.action(ctx, job)

	finishCtx, finishCancel := context.WithTimeout(context.WithoutCancel(ctx), finishTimeout)
	defer finishCancel()

	if err != nil {
		if errors.Is(context.Cause(ctx), errJobTimeout) {
			err = fmt.Errorf("%w after %s", errJobTimeout, s.jobTimeout)
		} else if ctx.Err() != nil {
			log.Warn("Job interrupted, leaving it to the next lease holder", "cause", context.Cause(ctx), "error", err)
			return
		}
		log.Error("Job failed", "error", err)
		ok, err := s.jobStorage.Fail(finishCtx, job.Id, s.owner, err.Error())
		if err != nil {
			log.Error("Record job failure failed", "error", err)
			return
		}
		if ok && job.Reply {
			s.publishReply(finishCtx, job.Id)
		}
		return
	}

	ok, err := s.jobStorage.Complete(finishCtx, job.Id, s.owner, s3Ids, result)
	if err != nil || !ok {
		// The job was not recorded as ours, so nothing will ever clean these outputs.
		log.Warn("Job result not recorded, deleting outputs", "ok", ok, "error", err)
		s.discardOutputs(finishCtx, s3Ids)
		return
	}
	// The outputs must outlive the job and are deleted after the TTL.
	log.Info("Job completed", "s3Ids", s3Ids)
	if job.Reply {
		s.publishReply(finishCtx, job.Id)
	}
}

// heartbeat renews the job lease until ctx ends, and cancels the job if the
// lease was lost to another pod.
func (s *ffmpegJobServiceImpl) heartbeat(ctx context.Context, cancel context.CancelCauseFunc, jobId uuid.UUID) {
	ticker := time.NewTicker(s.lease / 3)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			ok, err := s.jobStorage.ExtendLease(ctx, jobId, s.owner, s.lease)
			if err != nil {
				// Retry on the next tick; the lease is still valid for a while.
				s.log.Warn("Extend job lease failed", "jobId", jobId, "error", err)
				continue
			}
			if !ok {
				s.log.Warn("Job lease lost, stopping job", "jobId", jobId)
				cancel(errLeaseLost)
				return
			}
		}
	}
}

// deleteObjects deletes every given S3 object, also when one of them fails.
func (s *ffmpegJobServiceImpl) deleteObjects(ctx context.Context, s3Ids []string) error {
	var errs []error
	for _, s3Id := range s3Ids {
		if err := s.s3.Delete(ctx, s3Id); err != nil {
			errs = append(errs, fmt.Errorf("delete s3 object %s: %w", s3Id, err))
		}
	}
	return errors.Join(errs...)
}

// discardOutputs deletes the outputs of a job run that will not be recorded,
// even when ctx was cancelled.
func (s *ffmpegJobServiceImpl) discardOutputs(ctx context.Context, s3Ids []string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishTimeout)
	defer cancel()
	if err := s.deleteObjects(ctx, s3Ids); err != nil {
		s.log.Error("Delete job outputs failed", "s3Ids", s3Ids, "error", err)
	}
}

// runAction downloads the input from S3, runs the ffmpeg action of the job and
// uploads its outputs to S3. On error, the outputs uploaded so far are deleted.
func (s *ffmpegJobServiceImpl) runAction(ctx context.Context, job *entity.FfmpegJob) (entity.JobResult, []string, error) {
	// Read the input via WrapExternalS3Path (not WrapInternalS3Path): this job didn't
	// create the input object, so Close() must not delete it — only release
	// the locally-downloaded copy. Cleanup of the input is the responsibility
	// of whoever created it.
	input, err := s.tmpDataService.WrapExternalS3Path(ctx, job.InputS3Path)
	if err != nil {
		return entity.JobResult{}, nil, fmt.Errorf("resolve input: %w", err)
	}
	defer helper.QuietClose(input, s.log)

	switch job.Action {
	case entity.ActionExtractThumbnail:
		frame, err := ffmpeg.ExtractOneFrame(ctx, s.ffmpegCfg, input, s.log)
		if err != nil {
			return entity.JobResult{}, nil, fmt.Errorf("extract thumbnail: %w", err)
		}
		s3Path, err := s.uploadOutput(ctx, "image/jpeg", frame)
		if err != nil {
			return entity.JobResult{}, nil, fmt.Errorf("upload thumbnail: %w", err)
		}
		return entity.JobResult{OutputS3Path: s3Path}, []string{s3Path}, nil

	case entity.ActionConvertToMp4:
		mp4, err := ffmpeg.ConvertToMp4(ctx, s.ffmpegCfg, input, s.log)
		if err != nil {
			return entity.JobResult{}, nil, fmt.Errorf("convert to mp4: %w", err)
		}
		s3Path, err := s.uploadOutput(ctx, "video/mp4", mp4)
		if err != nil {
			return entity.JobResult{}, nil, fmt.Errorf("upload mp4: %w", err)
		}
		return entity.JobResult{OutputS3Path: s3Path}, []string{s3Path}, nil

	case entity.ActionSliceVideo:
		interval := time.Duration(job.IntervalSeconds) * time.Second
		overlap := time.Duration(job.OverlapSeconds) * time.Second
		slices, err := ffmpeg.SliceVideoWithOverlap(ctx, s.ffmpegCfg, input, interval, overlap, s.log)
		if err != nil {
			return entity.JobResult{}, nil, fmt.Errorf("slice video: %w", err)
		}
		result := entity.JobResult{Slices: make([]entity.SliceResult, 0, len(slices))}
		s3Ids := make([]string, 0, len(slices))
		for i, slice := range slices {
			s3Path, err := s.uploadOutput(ctx, "video/mp4", slice.Data)
			if err != nil {
				for _, remaining := range slices[i+1:] {
					helper.QuietClose(remaining.Data, s.log)
				}
				s.discardOutputs(ctx, s3Ids)
				return entity.JobResult{}, nil, fmt.Errorf("upload slice %d: %w", i, err)
			}
			result.Slices = append(result.Slices, entity.SliceResult{
				S3Path:    s3Path,
				StartTime: slice.StartTime,
				EndTime:   slice.EndTime,
			})
			s3Ids = append(s3Ids, s3Path)
		}
		return result, s3Ids, nil

	default:
		return entity.JobResult{}, nil, fmt.Errorf("unknown action %q", job.Action)
	}
}

// uploadOutput uploads a local ffmpeg output to temp S3 and deletes the local
// copy at once. The S3 object outlives this call: it is recorded in the job
// and deleted after the TTL.
func (s *ffmpegJobServiceImpl) uploadOutput(ctx context.Context, mime string, local temp.Data) (string, error) {
	defer helper.QuietClose(local, s.log)
	// The wrapper is not closed, as that would delete the upload; its only
	// local resource is local, closed above.
	s3Data, err := s.tmpDataService.WrapData(ctx, mime, local)
	if err != nil {
		return "", err
	}
	return s3Data.GetS3Path(ctx)
}

// resolveTtlSeconds maps the per-request retention_seconds value to the job TTL in seconds.
// < 0 → never expire (returns -1); > 0 → that many seconds; = 0 → defaultTTL.
func resolveTtlSeconds(retentionSeconds int32, defaultTTL time.Duration) int64 {
	switch {
	case retentionSeconds < 0:
		return -1
	case retentionSeconds > 0:
		return int64(retentionSeconds)
	default:
		return int64(defaultTTL / time.Second)
	}
}

// newOwnerId identifies this process in job leases: the hostname (the pod name
// in k8s) plus a random suffix, so two processes on one host don't collide.
func newOwnerId() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "ffmpeg-service"
	}
	return host + "-" + uuid.NewString()[:8]
}

func NewFfmpegJobService(
	cfg *conf.Config,
	tmpDataService commonservice.TmpDataService,
	s3 ffmpegstorage.TmpDataServiceS3OperationsAdapter,
	jobStorage ffmpegstorage.FfmpegJobStorage,
	publisher JobResultPublisher,
) (FfmpegJobService, error) {
	runCtx, cancelRun := context.WithCancel(context.Background())
	svc := &ffmpegJobServiceImpl{
		tmpDataService: tmpDataService,
		s3:             s3,
		jobStorage:     jobStorage,
		ffmpegCfg:      cfg.Ffmpeg,
		publisher:      publisher,
		owner:          newOwnerId(),
		jobTTL:         time.Duration(cfg.Job.JobTtlSeconds) * time.Second,
		lease:          time.Duration(cfg.Job.LeaseSeconds) * time.Second,
		jobTimeout:     time.Duration(cfg.Job.JobTimeoutSeconds) * time.Second,
		maxAttempts:    cfg.Job.MaxAttempts,
		slots:          make(chan struct{}, cfg.Job.MaxConcurrentJobs),
		runCtx:         runCtx,
		cancelRun:      cancelRun,
		log:            slog.With("service", "FfmpegJobService"),
	}
	svc.action = svc.runAction
	svc.log.Info("Job lease owner", "owner", svc.owner)
	return svc, nil
}
