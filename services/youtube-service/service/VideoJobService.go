package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/fikohc/memelo/common/helper"
	commonservice "github.com/fikohc/memelo/common/service"
	"github.com/fikohc/memelo/common/temp"
	"github.com/fikohc/memelo/youtube-service/conf"
	"github.com/fikohc/memelo/youtube-service/entity"
	ytstorage "github.com/fikohc/memelo/youtube-service/storage"
	"github.com/google/uuid"
)

var ErrJobNotFound = ytstorage.ErrJobNotFound

// Causes of a cancelled job context, besides service shutdown.
var (
	errJobTimeout = errors.New("job timed out")
	errLeaseLost  = errors.New("job lease lost")
)

// cleanupBatchSize caps how many expired jobs one CleanExpiredJobs call cleans.
const cleanupBatchSize = 100

// replyBatchSize caps how many results one PublishPendingReplies call publishes.
const replyBatchSize = 100

// finishTimeout bounds the DB writes that record a job result; they run even
// when the job context was cancelled, so a finished download is not lost.
const finishTimeout = 10 * time.Second

type VideoJobService interface {
	CreateJob(ctx context.Context, req entity.DownloadRequest) (uuid.UUID, error)
	GetJob(ctx context.Context, jobId uuid.UUID) (*entity.DownloadJob, error)
	// ResumeJobs claims up to limit unfinished jobs with a free lease and runs
	// them; a job out of attempts is failed instead.
	ResumeJobs(ctx context.Context, limit int) (int, error)
	// CleanExpiredJobs deletes the S3 objects of jobs past their TTL and marks them cleaned.
	CleanExpiredJobs(ctx context.Context) (int, error)
	// Shutdown stops the running jobs and releases their leases, so other pods take them over.
	Shutdown(ctx context.Context) error

	// SubmitIdempotent creates a job with the caller's id that publishes its
	// result once finished, and starts it; if the claim fails, the scheduler
	// of some pod starts it later. If a job with that id exists, no job is
	// created and a finished job publishes its result again. created reports
	// whether a new job was made.
	SubmitIdempotent(ctx context.Context, id uuid.UUID, req entity.DownloadRequest) (created bool, err error)
	// PublishPendingReplies publishes the results of finished jobs that were
	// not published yet, e.g. because Kafka was down or the pod crashed.
	PublishPendingReplies(ctx context.Context) (int, error)
}

type videoJobServiceImpl struct {
	downloader     YouTubeDownloader[temp.S3BackedData]
	tmpDataService commonservice.TmpDataService
	s3             ytstorage.TmpDataServiceS3OperationsAdapter
	jobStorage     ytstorage.DownloadJobStorage
	publisher      JobResultPublisher
	owner          string
	jobTTL         time.Duration
	lease          time.Duration
	// jobTimeout bounds one run of a job; the heartbeat would otherwise keep a
	// hung download leased forever.
	jobTimeout time.Duration
	// maxAttempts bounds how often a job is run, so a job that crashes its pod
	// is not retried forever.
	maxAttempts int
	// runCtx is cancelled on Shutdown to stop the running downloads.
	runCtx    context.Context
	cancelRun context.CancelFunc
	running   sync.WaitGroup
	log       *slog.Logger
}

func (s *videoJobServiceImpl) CreateJob(ctx context.Context, req entity.DownloadRequest) (uuid.UUID, error) {
	ttlSeconds := resolveTtlSeconds(req.RetentionSeconds, s.jobTTL)
	job, err := s.jobStorage.CreateLeased(ctx, req.YoutubeURL, ttlSeconds, s.owner, s.lease)
	if err != nil {
		return uuid.Nil, fmt.Errorf("create job: %w", err)
	}

	s.startJob(job)
	return job.Id, nil
}

func (s *videoJobServiceImpl) SubmitIdempotent(ctx context.Context, id uuid.UUID, req entity.DownloadRequest) (bool, error) {
	ttlSeconds := resolveTtlSeconds(req.RetentionSeconds, s.jobTTL)
	job, created, err := s.jobStorage.CreatePendingIdempotent(ctx, id, req.YoutubeURL, ttlSeconds)
	if err != nil {
		return false, fmt.Errorf("create job: %w", err)
	}

	if created {
		// The job is in the table already: if the claim fails, the scheduler
		// of some pod starts it later.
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

func (s *videoJobServiceImpl) PublishPendingReplies(ctx context.Context) (int, error) {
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
func (s *videoJobServiceImpl) publishReply(ctx context.Context, jobId uuid.UUID) {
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
func (s *videoJobServiceImpl) sendReply(ctx context.Context, job *entity.DownloadJob) bool {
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

func (s *videoJobServiceImpl) GetJob(ctx context.Context, jobId uuid.UUID) (*entity.DownloadJob, error) {
	return s.jobStorage.Get(ctx, jobId)
}

func (s *videoJobServiceImpl) ResumeJobs(ctx context.Context, limit int) (int, error) {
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
func (s *videoJobServiceImpl) failExhausted(ctx context.Context, job *entity.DownloadJob) {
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

func (s *videoJobServiceImpl) CleanExpiredJobs(ctx context.Context) (int, error) {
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

func (s *videoJobServiceImpl) Shutdown(ctx context.Context) error {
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

func (s *videoJobServiceImpl) startJob(job *entity.DownloadJob) {
	s.running.Add(1)
	go func() {
		defer s.running.Done()
		s.runJob(job)
	}()
}

// runJob downloads the video of a job this pod holds the lease of and records
// the result. If the pod shuts down or loses the lease, the job is left
// unfinished for the next lease holder; if it times out, it fails.
func (s *videoJobServiceImpl) runJob(job *entity.DownloadJob) {
	log := s.log.With("jobId", job.Id)
	leaseCtx, cancelLease := context.WithCancelCause(s.runCtx)
	defer cancelLease(nil)
	ctx, cancel := context.WithTimeoutCause(leaseCtx, s.jobTimeout, errJobTimeout)
	defer cancel()
	go s.heartbeat(ctx, cancelLease, job.Id)

	result, err := s.downloadAndStore(ctx, entity.DownloadRequest{YoutubeURL: job.Url})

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

	ok, err := s.jobStorage.Complete(finishCtx, job.Id, s.owner, []string{result.S3Path}, result.MimeType)
	if err != nil || !ok {
		// The job was not recorded as ours, so nothing will ever clean this upload.
		log.Warn("Job result not recorded, deleting upload", "ok", ok, "error", err)
		helper.QuietClose(result.S3Data, s.log)
		return
	}
	// The upload is not closed: it must outlive the job and is deleted after the TTL.
	log.Info("Job completed", "s3Path", result.S3Path)
	if job.Reply {
		s.publishReply(finishCtx, job.Id)
	}
}

// heartbeat renews the job lease until ctx ends, and cancels the job if the
// lease was lost to another pod.
func (s *videoJobServiceImpl) heartbeat(ctx context.Context, cancel context.CancelCauseFunc, jobId uuid.UUID) {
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

func (s *videoJobServiceImpl) deleteObjects(ctx context.Context, s3Ids []string) error {
	for _, s3Id := range s3Ids {
		if err := s.s3.Delete(ctx, s3Id); err != nil {
			return fmt.Errorf("delete s3 object %s: %w", s3Id, err)
		}
	}
	return nil
}

// downloadAndStore downloads the video, uploads to temp S3, and returns the result.
// The caller owns the S3Data in the result and is responsible for closing it.
func (s *videoJobServiceImpl) downloadAndStore(ctx context.Context, req entity.DownloadRequest) (*entity.VideoDownloadResult, error) {
	var mimeType string
	s3data, err := s.downloader.Download(
		ctx,
		req.YoutubeURL,
		func(ctx context.Context, reader io.Reader, mt string) (temp.S3BackedData, error) {
			mimeType = mt
			return s.tmpDataService.ByReaderUpload(ctx, mt, reader)
		})
	if err != nil {
		return nil, fmt.Errorf("download failed: %w", err)
	}

	s3path, err := s3data.GetS3Path(ctx)
	if err != nil {
		helper.QuietClose(s3data, s.log)
		return nil, fmt.Errorf("failed to get s3 path: %w", err)
	}

	return &entity.VideoDownloadResult{
		S3Path:   s3path,
		MimeType: mimeType,
		S3Data:   s3data,
	}, nil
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
		host = "youtube-service"
	}
	return host + "-" + uuid.NewString()[:8]
}

func NewVideoJobService(
	cfg *conf.Config,
	downloader YouTubeDownloader[temp.S3BackedData],
	tmpDataService commonservice.TmpDataService,
	s3 ytstorage.TmpDataServiceS3OperationsAdapter,
	jobStorage ytstorage.DownloadJobStorage,
	publisher JobResultPublisher,
) (VideoJobService, error) {
	runCtx, cancelRun := context.WithCancel(context.Background())
	svc := &videoJobServiceImpl{
		downloader:     downloader,
		tmpDataService: tmpDataService,
		s3:             s3,
		jobStorage:     jobStorage,
		publisher:      publisher,
		owner:          newOwnerId(),
		jobTTL:         time.Duration(cfg.YouTube.JobTtlSeconds) * time.Second,
		lease:          time.Duration(cfg.YouTube.LeaseSeconds) * time.Second,
		jobTimeout:     time.Duration(cfg.YouTube.JobTimeoutSeconds) * time.Second,
		maxAttempts:    cfg.YouTube.MaxAttempts,
		runCtx:         runCtx,
		cancelRun:      cancelRun,
		log:            slog.With("service", "VideoJobService"),
	}
	svc.log.Info("Job lease owner", "owner", svc.owner)
	return svc, nil
}
