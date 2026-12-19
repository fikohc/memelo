package service

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fikohc/memelo/common/temp"
	"github.com/fikohc/memelo/youtube-service/entity"
	ytstorage "github.com/fikohc/memelo/youtube-service/storage"
	"github.com/google/uuid"
)

// hangingDownloader never finishes a download until its context ends.
type hangingDownloader struct{}

func (hangingDownloader) Download(ctx context.Context, _ string, _ DownloadCallback[temp.S3BackedData]) (temp.S3BackedData, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// fakeJobStorage records how a job run ended; the other methods are unused.
type fakeJobStorage struct {
	ytstorage.DownloadJobStorage
	leaseHeld bool
	claimable []entity.DownloadJob

	mu        sync.Mutex
	failed    []string
	completed int
}

func (f *fakeJobStorage) ExtendLease(context.Context, uuid.UUID, string, time.Duration) (bool, error) {
	return f.leaseHeld, nil
}

func (f *fakeJobStorage) Fail(_ context.Context, _ uuid.UUID, _ string, errMsg string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failed = append(f.failed, errMsg)
	return true, nil
}

func (f *fakeJobStorage) ClaimCreated(context.Context, string, time.Duration, int) ([]entity.DownloadJob, error) {
	return f.claimable, nil
}

func (f *fakeJobStorage) Complete(context.Context, uuid.UUID, string, string, string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.completed++
	return true, nil
}

func newTestJobService(storage *fakeJobStorage, lease time.Duration, jobTimeout time.Duration) *videoJobServiceImpl {
	runCtx, cancelRun := context.WithCancel(context.Background())
	return &videoJobServiceImpl{
		downloader:  hangingDownloader{},
		jobStorage:  storage,
		objects:     noObjects{},
		owner:       "test-pod",
		lease:       lease,
		jobTimeout:  jobTimeout,
		maxAttempts: 3,
		runCtx:      runCtx,
		cancelRun:   cancelRun,
		log:         slog.Default(),
	}
}

// noObjects is a ledger without objects.
type noObjects struct{}

func (noObjects) ListReserved(context.Context, uuid.UUID, bool) ([]string, error) { return nil, nil }
func (noObjects) MarkDeleted(context.Context, uuid.UUID, string) error            { return nil }

func testJob() *entity.DownloadJob {
	return &entity.DownloadJob{Id: uuid.New(), Url: "https://youtu.be/x", Status: entity.JobStatusCreated}
}

func TestRunJob_Timeout_FailsJob(t *testing.T) {
	storage := &fakeJobStorage{leaseHeld: true}
	svc := newTestJobService(storage, time.Hour, 50*time.Millisecond)

	svc.runJob(testJob())

	if len(storage.failed) != 1 || !strings.Contains(storage.failed[0], "job timed out") {
		t.Fatalf("failures = %v, want one timeout", storage.failed)
	}
}

func TestRunJob_Shutdown_LeavesJobUnfinished(t *testing.T) {
	storage := &fakeJobStorage{leaseHeld: true}
	svc := newTestJobService(storage, time.Hour, time.Hour)
	time.AfterFunc(50*time.Millisecond, svc.cancelRun)

	svc.runJob(testJob())

	if len(storage.failed) != 0 || storage.completed != 0 {
		t.Fatalf("failures = %v, completed = %d, want the job left unfinished", storage.failed, storage.completed)
	}
}

func TestRunJob_LeaseLost_LeavesJobUnfinished(t *testing.T) {
	storage := &fakeJobStorage{leaseHeld: false}
	svc := newTestJobService(storage, 30*time.Millisecond, time.Hour)

	svc.runJob(testJob())

	if len(storage.failed) != 0 || storage.completed != 0 {
		t.Fatalf("failures = %v, completed = %d, want the job left unfinished", storage.failed, storage.completed)
	}
}

func TestResumeJobs_OutOfAttempts_FailsJobWithoutRunning(t *testing.T) {
	exhausted := testJob()
	exhausted.Attempts = 4
	storage := &fakeJobStorage{leaseHeld: true, claimable: []entity.DownloadJob{*exhausted}}
	svc := newTestJobService(storage, time.Hour, time.Hour)

	n, err := svc.ResumeJobs(context.Background(), 10)
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	svc.running.Wait()

	if n != 0 || len(storage.failed) != 1 || !strings.Contains(storage.failed[0], "gave up after 3 attempts") {
		t.Fatalf("resumed = %d, failures = %v, want none resumed and one give-up failure", n, storage.failed)
	}
}
