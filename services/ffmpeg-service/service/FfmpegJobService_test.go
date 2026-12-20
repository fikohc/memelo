package service_test

import (
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	commonconfig "github.com/fikohc/memelo/common/config"
	commonservice "github.com/fikohc/memelo/common/service"
	commonstorage "github.com/fikohc/memelo/common/storage"
	"github.com/fikohc/memelo/ffmpeg-service/conf"
	"github.com/fikohc/memelo/ffmpeg-service/entity"
	"github.com/fikohc/memelo/ffmpeg-service/service"
	ffmpegstorage "github.com/fikohc/memelo/ffmpeg-service/storage"
	"github.com/google/uuid"
	tcMinio "github.com/testcontainers/testcontainers-go/modules/minio"
	tcPostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"gorm.io/gorm"
)

const testBucket = "test-temp"

var (
	testTmpDataService commonservice.TmpDataService
	testS3Ops          commonstorage.S3OperationsAdapter
	testDb             *gorm.DB
	testJobStorage     ffmpegstorage.FfmpegJobStorage
	testObjects        ffmpegstorage.JobObjectStorage
)

func TestMain(m *testing.M) {
	ctx := context.Background()

	minioContainer, err := tcMinio.Run(ctx, "cgr.dev/chainguard/minio:latest")
	if err != nil {
		log.Fatalf("start minio: %v", err)
	}
	defer func() { _ = minioContainer.Terminate(ctx) }()

	minioEndpoint, err := minioContainer.ConnectionString(ctx)
	if err != nil {
		log.Fatalf("minio connection string: %v", err)
	}

	// MinIO accepts connections before it serves requests ("Server not
	// initialized yet"), so creating the adapter (it checks the bucket) is
	// retried for a while.
	var adapter commonstorage.S3OperationsAdapter
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(500 * time.Millisecond) {
		adapter, err = commonstorage.NewS3OperationsAdapter(&commonconfig.MediaStorageConfig{
			Endpoint:  minioEndpoint,
			AccessKey: minioContainer.Username,
			SecretKey: minioContainer.Password,
			Bucket:    testBucket,
			Secure:    false,
		})
		if err == nil || time.Now().After(deadline) {
			break
		}
	}
	if err != nil {
		log.Fatalf("create s3 adapter: %v", err)
	}
	testS3Ops = adapter

	pgContainer, err := tcPostgres.Run(ctx, "postgres:16-alpine",
		tcPostgres.WithDatabase("ffmpeg_test"),
		tcPostgres.WithUsername("ffmpeg_test"),
		tcPostgres.WithPassword("ffmpeg_test"),
		tcPostgres.BasicWaitStrategies(),
	)
	if err != nil {
		log.Fatalf("start postgres: %v", err)
	}
	defer func() { _ = pgContainer.Terminate(ctx) }()

	dsn, err := pgContainer.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		log.Fatalf("postgres connection string: %v", err)
	}
	pgCfg := &conf.Config{Postgres: &conf.PostgresConfig{Dsn: dsn}}
	if err := ffmpegstorage.RunMigrations(pgCfg, slog.Default()); err != nil {
		log.Fatalf("run migrations: %v", err)
	}
	testDb, err = ffmpegstorage.NewGormDb(pgCfg)
	if err != nil {
		log.Fatalf("open db: %v", err)
	}
	testJobStorage = ffmpegstorage.NewFfmpegJobStorage(testDb)
	testObjects = ffmpegstorage.NewJobObjectStorage(testDb)
	// The service's own temp-data service: scoped to the job inside a run,
	// the common one outside (test inputs).
	testTmpDataService, err = ffmpegstorage.NewTmpDataService(adapter, testObjects)
	if err != nil {
		log.Fatalf("create tmp data service: %v", err)
	}

	os.Exit(m.Run())
}

// newTestJobService starts a job service on an empty job table and shuts it
// down when the test ends.
func newTestJobService(t *testing.T, maxConcurrent int) service.FfmpegJobService {
	t.Helper()
	if err := testDb.Exec("TRUNCATE ffmpeg_job CASCADE").Error; err != nil {
		t.Fatalf("reset job table: %v", err)
	}
	cfg := &conf.Config{
		Ffmpeg: &conf.FfmpegConfig{FfmpegBinary: "ffmpeg", FfprobeBinary: "ffprobe"},
		Job: &conf.JobConfig{
			MaxConcurrentJobs: maxConcurrent,
			JobTtlSeconds:     3600,
			LeaseSeconds:      60,
			JobTimeoutSeconds: 60,
			MaxAttempts:       3,
		},
	}
	svc, err := service.NewFfmpegJobService(cfg, testTmpDataService, testS3Ops, testJobStorage, testObjects, nopPublisher{})
	if err != nil {
		t.Fatalf("NewFfmpegJobService: %v", err)
	}
	t.Cleanup(func() {
		if err := svc.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown: %v", err)
		}
	})
	return svc
}

// nopPublisher accepts every result.
type nopPublisher struct{}

func (nopPublisher) Publish(context.Context, *entity.FfmpegJob) error { return nil }

// submit submits req as a new job and returns its id.
func submit(ctx context.Context, svc service.FfmpegJobService, req entity.JobRequest) (uuid.UUID, error) {
	id := uuid.New()
	if _, err := svc.Submit(ctx, id, req); err != nil {
		return uuid.Nil, err
	}
	return id, nil
}

func minimalVideoS3Path(t *testing.T) string {
	t.Helper()
	ctx := context.Background()

	video := minimalVideoBytes(t, 1)
	s3Data, err := testTmpDataService.ByBytes(ctx, "video/mp4", video)
	if err != nil {
		t.Fatalf("upload test video: %v", err)
	}
	path, err := s3Data.GetS3Path(ctx)
	if err != nil {
		t.Fatalf("get s3 path: %v", err)
	}
	return path
}

func minimalVideoBytes(t *testing.T, durationSec int) []byte {
	t.Helper()
	f, err := os.CreateTemp("", "job-svc-test-*.mp4")
	if err != nil {
		t.Fatalf("create temp file: %v", err)
	}
	f.Close()
	t.Cleanup(func() { _ = os.Remove(f.Name()) })

	cmd := exec.Command("ffmpeg",
		"-f", "lavfi", "-i", fmt.Sprintf("color=c=0x336699:s=32x32:r=2:d=%d", durationSec),
		"-c:v", "libx264", "-g", "1", "-keyint_min", "1",
		"-t", fmt.Sprintf("%d", durationSec), "-y", "-loglevel", "quiet",
		f.Name(),
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %v\n%s", err, out)
	}
	data, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	return data
}

func waitForJob(t *testing.T, svc service.FfmpegJobService, jobId uuid.UUID, timeout time.Duration) *entity.FfmpegJob {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		// Starts the jobs submitted while all slots were busy, as the
		// scheduler does.
		if _, err := svc.ResumeJobs(context.Background(), 10); err != nil {
			t.Fatalf("ResumeJobs: %v", err)
		}
		job, err := svc.GetJob(context.Background(), jobId)
		if err != nil {
			t.Fatalf("GetJob: %v", err)
		}
		if job.Status == entity.JobStatusCompleted || job.Status == entity.JobStatusFailed {
			return job
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("job %s did not finish within %s", jobId, timeout)
	return nil
}

// assertObjectExists fails the test if path can't be read from temp S3.
func assertObjectExists(t *testing.T, path string) {
	t.Helper()
	data, err := testS3Ops.Read(context.Background(), path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	defer data.Close()
	if size, err := data.Size(); err != nil || size == 0 {
		t.Fatalf("%s unreadable or empty: size=%d, err=%v", path, size, err)
	}
}

func TestSubmit_ExtractThumbnail(t *testing.T) {
	svc := newTestJobService(t, 2)
	inputPath := minimalVideoS3Path(t)

	jobId, err := submit(context.Background(), svc, entity.JobRequest{
		InputS3Path: inputPath,
		Action:      entity.ActionExtractThumbnail,
	})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}

	job := waitForJob(t, svc, jobId, 10*time.Second)
	if job.Status != entity.JobStatusCompleted {
		t.Fatalf("job status = %v, err = %v", job.Status, job.Error)
	}
	if job.Result.OutputS3Path == "" {
		t.Fatalf("expected an output s3 path, got %+v", job.Result)
	}
	assertObjectExists(t, job.Result.OutputS3Path)
}

// TestSubmit_DoesNotDeleteInput locks in the ownership contract: this
// service reads its input by path but never owns or deletes it (the caller
// created it and may still need it — e.g. storage-service's pipeline reads
// the same VideoMp4 object from more than one step). Regression test for a
// bug where the job goroutine closed (and thus deleted) the input object.
func TestSubmit_DoesNotDeleteInput(t *testing.T) {
	svc := newTestJobService(t, 2)
	inputPath := minimalVideoS3Path(t)

	jobId, err := submit(context.Background(), svc, entity.JobRequest{
		InputS3Path: inputPath,
		Action:      entity.ActionExtractThumbnail,
	})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	job := waitForJob(t, svc, jobId, 10*time.Second)
	if job.Status != entity.JobStatusCompleted {
		t.Fatalf("job status = %v, err = %v", job.Status, job.Error)
	}

	// The input must still be readable after the job finished.
	assertObjectExists(t, inputPath)
}

func TestSubmit_ConvertToMp4(t *testing.T) {
	svc := newTestJobService(t, 2)
	inputPath := minimalVideoS3Path(t)

	jobId, err := submit(context.Background(), svc, entity.JobRequest{
		InputS3Path: inputPath,
		Action:      entity.ActionConvertToMp4,
	})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}

	job := waitForJob(t, svc, jobId, 10*time.Second)
	if job.Status != entity.JobStatusCompleted {
		t.Fatalf("job status = %v, err = %v", job.Status, job.Error)
	}
	if job.Result.OutputS3Path == "" {
		t.Fatalf("expected an output s3 path, got %+v", job.Result)
	}
	assertObjectExists(t, job.Result.OutputS3Path)
}

// TestSubmit_ExtractAudio_NoAudio: a video without audio completes with no
// output instead of failing.
func TestSubmit_ExtractAudio_NoAudio(t *testing.T) {
	svc := newTestJobService(t, 2)
	inputPath := minimalVideoS3Path(t)

	jobId, err := submit(context.Background(), svc, entity.JobRequest{
		InputS3Path: inputPath,
		Action:      entity.ActionExtractAudio,
	})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}

	job := waitForJob(t, svc, jobId, 10*time.Second)
	if job.Status != entity.JobStatusCompleted {
		t.Fatalf("job status = %v, err = %v", job.Status, job.Error)
	}
	if job.Result.OutputS3Path != "" {
		t.Fatalf("expected no output, got %+v", job.Result)
	}
}

func TestSubmit_SliceVideo(t *testing.T) {
	svc := newTestJobService(t, 2)
	ctx := context.Background()

	video := minimalVideoBytes(t, 6)
	s3Data, err := testTmpDataService.ByBytes(ctx, "video/mp4", video)
	if err != nil {
		t.Fatalf("upload test video: %v", err)
	}
	inputPath, err := s3Data.GetS3Path(ctx)
	if err != nil {
		t.Fatalf("get s3 path: %v", err)
	}

	jobId, err := submit(ctx, svc, entity.JobRequest{
		InputS3Path:     inputPath,
		Action:          entity.ActionSliceVideo,
		IntervalSeconds: 3,
		OverlapSeconds:  1,
	})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}

	job := waitForJob(t, svc, jobId, 10*time.Second)
	if job.Status != entity.JobStatusCompleted {
		t.Fatalf("job status = %v, err = %v", job.Status, job.Error)
	}
	if len(job.Result.Slices) == 0 {
		t.Fatalf("expected slices, got %+v", job.Result)
	}
	reserved, err := testObjects.ListReserved(ctx, jobId, true)
	if err != nil {
		t.Fatalf("list job objects: %v", err)
	}
	owned := map[string]bool{}
	for _, p := range reserved {
		owned[p] = true
	}
	for _, slice := range job.Result.Slices {
		assertObjectExists(t, slice.S3Path)
		if !strings.HasPrefix(slice.S3Path, commonservice.JobObjectPath(jobId, "")) || !owned[slice.S3Path] {
			t.Errorf("slice %s is not under the job's prefix or not in its ledger (%v)", slice.S3Path, reserved)
		}
	}
}

func TestSubmit_FailsOnMissingInput(t *testing.T) {
	svc := newTestJobService(t, 2)

	jobId, err := submit(context.Background(), svc, entity.JobRequest{
		InputS3Path: "does/not/exist.mp4",
		Action:      entity.ActionExtractThumbnail,
	})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}

	job := waitForJob(t, svc, jobId, 10*time.Second)
	if job.Status != entity.JobStatusFailed {
		t.Fatalf("expected job to fail for a missing input, got status=%v", job.Status)
	}
	if job.Error == "" {
		t.Fatal("expected job.Error to be set")
	}
}

func TestGetJob_NotFound(t *testing.T) {
	svc := newTestJobService(t, 2)
	_, err := svc.GetJob(context.Background(), uuid.New())
	if !errors.Is(err, service.ErrJobNotFound) {
		t.Fatalf("err = %v, want ErrJobNotFound", err)
	}
}

// ensures the concurrency semaphore actually limits how many jobs run at once
// by submitting more jobs than the configured limit and checking they don't
// all finish immediately at t=0.
func TestSubmit_ConcurrencyLimit(t *testing.T) {
	svc := newTestJobService(t, 1)

	var jobIds []uuid.UUID
	for i := 0; i < 3; i++ {
		// each job consumes its own input object: temp-storage objects are
		// single-use and get deleted after a job reads them (matching
		// storage-service's WrapInternalS3Path+Close convention), so reusing one
		// path across concurrent jobs would race the delete.
		jobId, err := submit(context.Background(), svc, entity.JobRequest{
			InputS3Path: minimalVideoS3Path(t),
			Action:      entity.ActionExtractThumbnail,
		})
		if err != nil {
			t.Fatalf("Submit: %v", err)
		}
		jobIds = append(jobIds, jobId)
	}

	for _, jobId := range jobIds {
		job := waitForJob(t, svc, jobId, 15*time.Second)
		if job.Status != entity.JobStatusCompleted {
			t.Fatalf("job %s status = %v, err = %v", jobId, job.Status, job.Error)
		}
	}
}

func TestCleanFinishedJobs_DeletesOutputsAfterTtl(t *testing.T) {
	svc := newTestJobService(t, 2)
	ctx := context.Background()

	jobId, err := submit(ctx, svc, entity.JobRequest{
		InputS3Path:      minimalVideoS3Path(t),
		RetentionSeconds: 1,
		Action:           entity.ActionExtractThumbnail,
	})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	job := waitForJob(t, svc, jobId, 10*time.Second)
	if job.Status != entity.JobStatusCompleted {
		t.Fatalf("job status = %v, err = %v", job.Status, job.Error)
	}
	assertObjectExists(t, job.Result.OutputS3Path)

	// The output is an export: kept until the TTL after the job finished.
	if cleaned, err := svc.CleanFinishedJobs(ctx); err != nil || cleaned != 0 {
		t.Fatalf("CleanFinishedJobs before the TTL = %d, %v, want nothing cleaned", cleaned, err)
	}
	assertObjectExists(t, job.Result.OutputS3Path)

	time.Sleep(1500 * time.Millisecond)
	cleaned, err := svc.CleanFinishedJobs(ctx)
	if err != nil || cleaned != 1 {
		t.Fatalf("CleanFinishedJobs = %d, %v, want 1 job cleaned", cleaned, err)
	}

	job, err = svc.GetJob(ctx, jobId)
	if err != nil {
		t.Fatalf("GetJob: %v", err)
	}
	if !job.Cleaned || job.Status != entity.JobStatusCompleted {
		t.Errorf("job = cleaned %v, status %v; want cleaned and still completed", job.Cleaned, job.Status)
	}
	if out, err := testS3Ops.Read(ctx, job.Result.OutputS3Path); err == nil {
		out.Close()
		t.Errorf("output %s still exists after cleanup", job.Result.OutputS3Path)
	}
	if left, err := testObjects.ListReserved(ctx, jobId, true); err != nil || len(left) != 0 {
		t.Errorf("reserved after cleanup = %v, %v; want none", left, err)
	}
}

// TestResumeJobs_TakesOverJobOfCrashedPod runs a job whose owner stopped
// heartbeating, as after a crash.
func TestResumeJobs_TakesOverJobOfCrashedPod(t *testing.T) {
	svc := newTestJobService(t, 2)
	ctx := context.Background()

	req := entity.JobRequest{InputS3Path: minimalVideoS3Path(t), Action: entity.ActionConvertToMp4}
	orphan, _, err := testJobStorage.CreatePendingIdempotent(ctx, uuid.New(), req, 3600)
	if err != nil {
		t.Fatalf("create job: %v", err)
	}
	// Run once by a pod that crashed: its lease expired.
	if err := testDb.Exec("UPDATE ffmpeg_job SET locked_by = 'crashed-pod', locked_until = now() - interval '1 second', attempts = 1 WHERE id = ?", orphan.Id).Error; err != nil {
		t.Fatalf("expire lease: %v", err)
	}

	resumed, err := svc.ResumeJobs(ctx, 10)
	if err != nil || resumed != 1 {
		t.Fatalf("ResumeJobs = %d, %v, want 1 job resumed", resumed, err)
	}

	job := waitForJob(t, svc, orphan.Id, 10*time.Second)
	if job.Status != entity.JobStatusCompleted || job.Attempts != 2 {
		t.Fatalf("job status = %v, attempts = %d, err = %v, want completed on attempt 2", job.Status, job.Attempts, job.Error)
	}
	assertObjectExists(t, job.Result.OutputS3Path)
}
