package functional_test

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/fikohc/memelo/ffmpeg-service/entity"
	ffmpegstorage "github.com/fikohc/memelo/ffmpeg-service/storage"
	"github.com/google/uuid"
)

const (
	ownerA = "pod-a"
	ownerB = "pod-b"
	lease  = time.Minute
	ttl    = int64(3600)
)

var testRequest = entity.JobRequest{
	InputS3Path:     "in.mp4",
	Action:          entity.ActionSliceVideo,
	IntervalSeconds: 15,
	OverlapSeconds:  2,
}

func result(s3Path string) entity.JobResult {
	return entity.JobResult{OutputS3Path: s3Path}
}

func resetState(t *testing.T) {
	t.Helper()
	if err := testDb.Exec("TRUNCATE ffmpeg_job").Error; err != nil {
		t.Fatalf("reset state: %v", err)
	}
}

func createJob(t *testing.T, owner string, ttlSeconds int64) *entity.FfmpegJob {
	t.Helper()
	job, err := testStorage.CreateLeased(context.Background(), testRequest, ttlSeconds, owner, lease)
	if err != nil {
		t.Fatalf("create job: %v", err)
	}
	return job
}

// expireLease makes the job's lease free, as if its owner stopped heartbeating.
func expireLease(t *testing.T, id uuid.UUID) {
	t.Helper()
	if err := testDb.Exec("UPDATE ffmpeg_job SET locked_until = now() - interval '1 second' WHERE id = ?", id).Error; err != nil {
		t.Fatalf("expire lease: %v", err)
	}
}

// ageJob moves the job's start date into the past, past a TTL of up to an hour.
func ageJob(t *testing.T, id uuid.UUID) {
	t.Helper()
	if err := testDb.Exec("UPDATE ffmpeg_job SET start_date = now() - interval '2 hours' WHERE id = ?", id).Error; err != nil {
		t.Fatalf("age job: %v", err)
	}
}

func getJob(t *testing.T, id uuid.UUID) *entity.FfmpegJob {
	t.Helper()
	job, err := testStorage.Get(context.Background(), id)
	if err != nil {
		t.Fatalf("get job: %v", err)
	}
	return job
}

func TestCreateLeased_StoresJobLeasedToOwner(t *testing.T) {
	resetState(t)

	created := createJob(t, ownerA, ttl)
	job := getJob(t, created.Id)

	if job.Status != entity.JobStatusCreated {
		t.Errorf("status = %q, want %q", job.Status, entity.JobStatusCreated)
	}
	if job.LockedBy == nil || *job.LockedBy != ownerA {
		t.Errorf("locked_by = %v, want %q", job.LockedBy, ownerA)
	}
	if job.LockedUntil == nil || !job.LockedUntil.After(time.Now()) {
		t.Errorf("locked_until = %v, want a future time", job.LockedUntil)
	}
	if job.TtlSeconds != ttl || len(job.S3Ids) != 0 {
		t.Errorf("ttl = %d, s3Ids = %v, want %d and none", job.TtlSeconds, job.S3Ids, ttl)
	}
	if job.Action != testRequest.Action || job.InputS3Path != testRequest.InputS3Path ||
		job.IntervalSeconds != testRequest.IntervalSeconds || job.OverlapSeconds != testRequest.OverlapSeconds {
		t.Errorf("request = %s %s %d/%d, want %+v", job.Action, job.InputS3Path, job.IntervalSeconds, job.OverlapSeconds, testRequest)
	}
}

func TestGet_UnknownJob_ReturnsNotFound(t *testing.T) {
	resetState(t)

	_, err := testStorage.Get(context.Background(), uuid.New())
	if !errors.Is(err, ffmpegstorage.ErrJobNotFound) {
		t.Fatalf("err = %v, want ErrJobNotFound", err)
	}
}

func TestClaimCreated_SkipsLiveLease_TakesExpiredLease(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	job := createJob(t, ownerA, ttl)

	claimed, err := testStorage.ClaimCreated(ctx, ownerB, lease, 10)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if len(claimed) != 0 {
		t.Fatalf("claimed %d jobs under a live lease, want 0", len(claimed))
	}

	expireLease(t, job.Id)
	claimed, err = testStorage.ClaimCreated(ctx, ownerB, lease, 10)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if len(claimed) != 1 || claimed[0].Id != job.Id {
		t.Fatalf("claimed %v, want job %s", claimed, job.Id)
	}
	if claimed[0].LockedBy == nil || *claimed[0].LockedBy != ownerB {
		t.Errorf("locked_by = %v, want %q", claimed[0].LockedBy, ownerB)
	}
}

func TestClaimCreated_RespectsLimit_SkipsExpiredAndFinishedJobs(t *testing.T) {
	resetState(t)
	ctx := context.Background()

	var open []uuid.UUID
	for range 3 {
		job := createJob(t, ownerA, ttl)
		expireLease(t, job.Id)
		open = append(open, job.Id)
	}
	expired := createJob(t, ownerA, ttl)
	expireLease(t, expired.Id)
	ageJob(t, expired.Id)
	completed := createJob(t, ownerA, ttl)
	if ok, err := testStorage.Complete(ctx, completed.Id, ownerA, []string{"a.mp4"}, result("a.mp4")); err != nil || !ok {
		t.Fatalf("complete: ok=%v err=%v", ok, err)
	}

	first, err := testStorage.ClaimCreated(ctx, ownerB, lease, 2)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	rest, err := testStorage.ClaimCreated(ctx, ownerB, lease, 10)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if len(first) != 2 || len(rest) != 1 {
		t.Fatalf("claimed %d then %d jobs, want 2 then 1", len(first), len(rest))
	}

	claimed := map[uuid.UUID]bool{}
	for _, job := range append(first, rest...) {
		claimed[job.Id] = true
	}
	for _, id := range open {
		if !claimed[id] {
			t.Errorf("open job %s not claimed", id)
		}
	}
}

func TestClaimCreated_ConcurrentClaims_TakeEachJobOnce(t *testing.T) {
	resetState(t)
	const jobs = 20
	const pods = 5
	for range jobs {
		expireLease(t, createJob(t, ownerA, ttl).Id)
	}

	var mu sync.Mutex
	var wg sync.WaitGroup
	seen := map[uuid.UUID]int{}
	for i := range pods {
		wg.Add(1)
		go func() {
			defer wg.Done()
			claimed, err := testStorage.ClaimCreated(context.Background(), uuid.NewString(), lease, jobs)
			if err != nil {
				t.Errorf("pod %d claim: %v", i, err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			for _, job := range claimed {
				seen[job.Id]++
			}
		}()
	}
	wg.Wait()

	if len(seen) != jobs {
		t.Errorf("claimed %d distinct jobs, want %d", len(seen), jobs)
	}
	for id, n := range seen {
		if n != 1 {
			t.Errorf("job %s claimed %d times", id, n)
		}
	}
}

func TestLeaseOwnership_OnlyOwnerCanExtendAndFinish(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	job := createJob(t, ownerA, ttl)

	if ok, err := testStorage.ExtendLease(ctx, job.Id, ownerB, lease); err != nil || ok {
		t.Errorf("extend by non-owner: ok=%v err=%v, want false", ok, err)
	}
	if ok, err := testStorage.Complete(ctx, job.Id, ownerB, []string{"b.mp4"}, result("b.mp4")); err != nil || ok {
		t.Errorf("complete by non-owner: ok=%v err=%v, want false", ok, err)
	}
	if ok, err := testStorage.ExtendLease(ctx, job.Id, ownerA, lease); err != nil || !ok {
		t.Errorf("extend by owner: ok=%v err=%v, want true", ok, err)
	}
	if ok, err := testStorage.Complete(ctx, job.Id, ownerA, []string{"a.mp4"}, result("a.mp4")); err != nil || !ok {
		t.Fatalf("complete by owner: ok=%v err=%v, want true", ok, err)
	}

	done := getJob(t, job.Id)
	if done.Status != entity.JobStatusCompleted || done.Result.OutputS3Path != "a.mp4" {
		t.Errorf("status = %q, output = %q, want completed a.mp4", done.Status, done.Result.OutputS3Path)
	}
	if len(done.S3Ids) != 1 || done.S3Ids[0] != "a.mp4" {
		t.Errorf("s3Ids = %v, want [a.mp4]", done.S3Ids)
	}
	if done.LockedBy != nil || done.LockedUntil != nil {
		t.Errorf("lease = %v/%v, want released", done.LockedBy, done.LockedUntil)
	}

	if ok, err := testStorage.Fail(ctx, job.Id, ownerA, "late failure"); err != nil || ok {
		t.Errorf("fail after complete: ok=%v err=%v, want false", ok, err)
	}
}

func TestClaimExpired_TakesOnlyExpiredJobsWithFreeLease(t *testing.T) {
	resetState(t)
	ctx := context.Background()

	expired := createJob(t, ownerA, ttl)
	if ok, err := testStorage.Complete(ctx, expired.Id, ownerA, []string{"a.mp4"}, result("a.mp4")); err != nil || !ok {
		t.Fatalf("complete: ok=%v err=%v", ok, err)
	}
	ageJob(t, expired.Id)

	neverExpires := createJob(t, ownerA, -1)
	expireLease(t, neverExpires.Id)
	ageJob(t, neverExpires.Id)

	running := createJob(t, ownerA, ttl)
	ageJob(t, running.Id)

	createJob(t, ownerA, ttl)

	claimed, err := testStorage.ClaimExpired(ctx, ownerB, lease, 10)
	if err != nil {
		t.Fatalf("claim expired: %v", err)
	}
	if len(claimed) != 1 || claimed[0].Id != expired.Id {
		t.Fatalf("claimed %v, want only job %s", claimed, expired.Id)
	}
	if len(claimed[0].S3Ids) != 1 || claimed[0].S3Ids[0] != "a.mp4" {
		t.Errorf("s3Ids = %v, want [a.mp4]", claimed[0].S3Ids)
	}

	if ok, err := testStorage.MarkCleaned(ctx, expired.Id, ownerB); err != nil || !ok {
		t.Fatalf("mark cleaned: ok=%v err=%v", ok, err)
	}
	if status := getJob(t, expired.Id).Status; status != entity.JobStatusCleaned {
		t.Errorf("status = %q, want %q", status, entity.JobStatusCleaned)
	}

	claimed, err = testStorage.ClaimExpired(ctx, ownerB, lease, 10)
	if err != nil {
		t.Fatalf("claim expired: %v", err)
	}
	if len(claimed) != 0 {
		t.Errorf("claimed %d jobs after cleaning, want 0", len(claimed))
	}
}

func TestReleaseOwned_LetsOtherPodsClaimAtOnce(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	job := createJob(t, ownerA, ttl)

	if err := testStorage.ReleaseOwned(ctx, ownerA); err != nil {
		t.Fatalf("release: %v", err)
	}

	claimed, err := testStorage.ClaimCreated(ctx, ownerB, lease, 10)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if len(claimed) != 1 || claimed[0].Id != job.Id {
		t.Fatalf("claimed %v, want job %s", claimed, job.Id)
	}
}

func TestAttempts_CountedOnClaim_RefundedOnRelease(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	job := createJob(t, ownerA, ttl)
	if job.Attempts != 1 {
		t.Fatalf("attempts after create = %d, want 1", job.Attempts)
	}

	// A crashed pod's lease expires: taking the job over is a new attempt.
	expireLease(t, job.Id)
	claimed, err := testStorage.ClaimCreated(ctx, ownerB, lease, 10)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if len(claimed) != 1 || claimed[0].Attempts != 2 {
		t.Fatalf("claimed %v, want job %s at attempt 2", claimed, job.Id)
	}

	// A graceful shutdown gives the interrupted attempt back.
	if err := testStorage.ReleaseOwned(ctx, ownerB); err != nil {
		t.Fatalf("release: %v", err)
	}
	if attempts := getJob(t, job.Id).Attempts; attempts != 1 {
		t.Errorf("attempts after release = %d, want 1", attempts)
	}
	claimed, err = testStorage.ClaimCreated(ctx, ownerA, lease, 10)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if len(claimed) != 1 || claimed[0].Attempts != 2 {
		t.Fatalf("claimed %v, want job %s at attempt 2", claimed, job.Id)
	}
}

func TestReleaseOwned_KeepsAttemptsOfFinishedJobs(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	job := createJob(t, ownerA, ttl)
	if ok, err := testStorage.Complete(ctx, job.Id, ownerA, []string{"a.mp4"}, result("a.mp4")); err != nil || !ok {
		t.Fatalf("complete: ok=%v err=%v", ok, err)
	}
	ageJob(t, job.Id)

	// The cleanup lease of a finished job is released without touching attempts.
	if _, err := testStorage.ClaimExpired(ctx, ownerA, lease, 10); err != nil {
		t.Fatalf("claim expired: %v", err)
	}
	if err := testStorage.ReleaseOwned(ctx, ownerA); err != nil {
		t.Fatalf("release: %v", err)
	}
	if attempts := getJob(t, job.Id).Attempts; attempts != 1 {
		t.Errorf("attempts = %d, want 1", attempts)
	}
}

func TestComplete_StoresSlices(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	job := createJob(t, ownerA, ttl)
	slices := entity.JobResult{Slices: []entity.SliceResult{
		{S3Path: "a.mp4", StartTime: 0, EndTime: 15},
		{S3Path: "b.mp4", StartTime: 13, EndTime: 28},
	}}

	if ok, err := testStorage.Complete(ctx, job.Id, ownerA, []string{"a.mp4", "b.mp4"}, slices); err != nil || !ok {
		t.Fatalf("complete: ok=%v err=%v", ok, err)
	}

	done := getJob(t, job.Id)
	if !reflect.DeepEqual(done.Result, slices) {
		t.Errorf("result = %+v, want %+v", done.Result, slices)
	}
	if !reflect.DeepEqual(done.S3Ids, []string{"a.mp4", "b.mp4"}) {
		t.Errorf("s3Ids = %v, want [a.mp4 b.mp4]", done.S3Ids)
	}
}
