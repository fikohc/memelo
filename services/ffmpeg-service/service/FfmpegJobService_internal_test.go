package service

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fikohc/memelo/ffmpeg-service/entity"
	ffmpegstorage "github.com/fikohc/memelo/ffmpeg-service/storage"
	"github.com/google/uuid"
)

// hangingAction never finishes until its context ends, and counts its runs.
type hangingAction struct {
	runs atomic.Int32
}

func (a *hangingAction) run(ctx context.Context, _ *entity.FfmpegJob) (entity.JobResult, error) {
	a.runs.Add(1)
	<-ctx.Done()
	return entity.JobResult{}, ctx.Err()
}

// noObjects is a ledger without objects.
type noObjects struct{}

func (noObjects) ListReserved(context.Context, uuid.UUID, bool) ([]string, error) { return nil, nil }
func (noObjects) MarkDeleted(context.Context, uuid.UUID, string) error            { return nil }

// fakeJobStorage records how a job run ended; the other methods are unused.
type fakeJobStorage struct {
	ffmpegstorage.FfmpegJobStorage
	leaseHeld bool
	claimable []entity.FfmpegJob

	mu          sync.Mutex
	failed      []string
	completed   int
	claimLimits []int
}

func (f *fakeJobStorage) ExtendLease(context.Context, uuid.UUID, string, time.Duration) (bool, error) {
	return f.leaseHeld, nil
}

func (f *fakeJobStorage) ClaimCreated(_ context.Context, _ string, _ time.Duration, limit int) ([]entity.FfmpegJob, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.claimLimits = append(f.claimLimits, limit)
	return f.claimable, nil
}

func (f *fakeJobStorage) Fail(_ context.Context, _ uuid.UUID, _ string, errMsg string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failed = append(f.failed, errMsg)
	return true, nil
}

func (f *fakeJobStorage) Complete(context.Context, uuid.UUID, string, entity.JobResult) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.completed++
	return true, nil
}

func newTestJobService(storage *fakeJobStorage, action *hangingAction, lease time.Duration, jobTimeout time.Duration, slots int) *ffmpegJobServiceImpl {
	runCtx, cancelRun := context.WithCancel(context.Background())
	return &ffmpegJobServiceImpl{
		jobStorage:  storage,
		objects:     noObjects{},
		action:      action.run,
		owner:       "test-pod",
		lease:       lease,
		jobTimeout:  jobTimeout,
		maxAttempts: 3,
		slots:       make(chan struct{}, slots),
		runCtx:      runCtx,
		cancelRun:   cancelRun,
		log:         slog.Default(),
	}
}

func testJob() *entity.FfmpegJob {
	return &entity.FfmpegJob{Id: uuid.New(), Action: entity.ActionConvertToMp4, InputS3Path: "in.mp4", Status: entity.JobStatusCreated, Attempts: 1}
}

func TestRunJob_Timeout_FailsJob(t *testing.T) {
	storage := &fakeJobStorage{leaseHeld: true}
	svc := newTestJobService(storage, &hangingAction{}, time.Hour, 50*time.Millisecond, 1)

	svc.runJob(testJob())

	if len(storage.failed) != 1 || !strings.Contains(storage.failed[0], "job timed out") {
		t.Fatalf("failures = %v, want one timeout", storage.failed)
	}
}

func TestRunJob_Shutdown_LeavesJobUnfinished(t *testing.T) {
	storage := &fakeJobStorage{leaseHeld: true}
	svc := newTestJobService(storage, &hangingAction{}, time.Hour, time.Hour, 1)
	time.AfterFunc(50*time.Millisecond, svc.cancelRun)

	svc.runJob(testJob())

	if len(storage.failed) != 0 || storage.completed != 0 {
		t.Fatalf("failures = %v, completed = %d, want the job left unfinished", storage.failed, storage.completed)
	}
}

func TestRunJob_LeaseLost_LeavesJobUnfinished(t *testing.T) {
	storage := &fakeJobStorage{leaseHeld: false}
	svc := newTestJobService(storage, &hangingAction{}, 30*time.Millisecond, time.Hour, 1)

	svc.runJob(testJob())

	if len(storage.failed) != 0 || storage.completed != 0 {
		t.Fatalf("failures = %v, completed = %d, want the job left unfinished", storage.failed, storage.completed)
	}
}

func TestRunJob_ShutdownWhileWaitingForSlot_LeavesJobUnfinished(t *testing.T) {
	storage := &fakeJobStorage{leaseHeld: true}
	action := &hangingAction{}
	svc := newTestJobService(storage, action, time.Hour, 50*time.Millisecond, 1)
	svc.slots <- struct{}{} // another job holds the only slot
	time.AfterFunc(100*time.Millisecond, svc.cancelRun)

	svc.runJob(testJob())

	if action.runs.Load() != 0 || len(storage.failed) != 0 || storage.completed != 0 {
		t.Fatalf("runs = %d, failures = %v, completed = %d, want the job left unfinished without running",
			action.runs.Load(), storage.failed, storage.completed)
	}
}

func TestResumeJobs_OutOfAttempts_FailsJobWithoutRunning(t *testing.T) {
	exhausted := testJob()
	exhausted.Attempts = 4
	storage := &fakeJobStorage{leaseHeld: true, claimable: []entity.FfmpegJob{*exhausted}}
	action := &hangingAction{}
	svc := newTestJobService(storage, action, time.Hour, time.Hour, 1)

	n, err := svc.ResumeJobs(context.Background(), 10)
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	svc.running.Wait()

	if n != 0 || action.runs.Load() != 0 || len(storage.failed) != 1 || !strings.Contains(storage.failed[0], "gave up after 3 attempts") {
		t.Fatalf("resumed = %d, runs = %d, failures = %v, want none resumed and one give-up failure", n, action.runs.Load(), storage.failed)
	}
}

func TestResumeJobs_ClaimsOnlyFreeSlots(t *testing.T) {
	storage := &fakeJobStorage{leaseHeld: true}
	svc := newTestJobService(storage, &hangingAction{}, time.Hour, time.Hour, 2)

	svc.active.Store(1)
	if _, err := svc.ResumeJobs(context.Background(), 10); err != nil {
		t.Fatalf("resume: %v", err)
	}
	svc.active.Store(2)
	if _, err := svc.ResumeJobs(context.Background(), 10); err != nil {
		t.Fatalf("resume: %v", err)
	}

	if len(storage.claimLimits) != 1 || storage.claimLimits[0] != 1 {
		t.Fatalf("claim limits = %v, want one claim of 1 job, none when busy", storage.claimLimits)
	}
}
