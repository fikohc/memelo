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
	if err := testDb.Exec("TRUNCATE ffmpeg_job CASCADE").Error; err != nil {
		t.Fatalf("reset state: %v", err)
	}
}

func createJob(t *testing.T, owner string, ttlSeconds int64) *entity.FfmpegJob {
	t.Helper()
	ctx := context.Background()
	created, _, err := testStorage.CreatePendingIdempotent(ctx, uuid.New(), testRequest, ttlSeconds)
	if err != nil {
		t.Fatalf("create job: %v", err)
	}
	// Leased to owner as by a claim, without claiming other jobs.
	if err := testDb.Exec("UPDATE ffmpeg_job SET locked_by = ?, locked_until = now() + ? * interval '1 second', attempts = 1 WHERE id = ?",
		owner, lease.Seconds(), created.Id).Error; err != nil {
		t.Fatalf("lease job: %v", err)
	}
	return getJob(t, created.Id)
}

// expireLease makes the job's lease free, as if its owner stopped heartbeating.
func expireLease(t *testing.T, id uuid.UUID) {
	t.Helper()
	if err := testDb.Exec("UPDATE ffmpeg_job SET locked_until = now() - interval '1 second' WHERE id = ?", id).Error; err != nil {
		t.Fatalf("expire lease: %v", err)
	}
}

// markDeleted marks the job's reserved objects deleted, as the cleanup does
// after deleting them (these tests have no S3).
func markDeleted(t *testing.T, id uuid.UUID, withExport bool) {
	t.Helper()
	ctx := context.Background()
	paths, err := testObjects.ListReserved(ctx, id, withExport)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range paths {
		if err := testObjects.MarkDeleted(ctx, id, p); err != nil {
			t.Fatal(err)
		}
	}
}

// ageJob moves the job's start (and end) date into the past, past a TTL of
// up to an hour.
func ageJob(t *testing.T, id uuid.UUID) {
	t.Helper()
	if err := testDb.Exec("UPDATE ffmpeg_job SET start_date = now() - interval '2 hours', finished_at = finished_at - interval '2 hours' WHERE id = ?", id).Error; err != nil {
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
	if ok, err := testStorage.Complete(ctx, completed.Id, ownerA, result("a.mp4")); err != nil || !ok {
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
	if ok, err := testStorage.Complete(ctx, job.Id, ownerB, result("b.mp4")); err != nil || ok {
		t.Errorf("complete by non-owner: ok=%v err=%v, want false", ok, err)
	}
	if ok, err := testStorage.ExtendLease(ctx, job.Id, ownerA, lease); err != nil || !ok {
		t.Errorf("extend by owner: ok=%v err=%v, want true", ok, err)
	}
	if ok, err := testStorage.Complete(ctx, job.Id, ownerA, result("a.mp4")); err != nil || !ok {
		t.Fatalf("complete by owner: ok=%v err=%v, want true", ok, err)
	}

	done := getJob(t, job.Id)
	if done.Status != entity.JobStatusCompleted || done.Result.OutputS3Path != "a.mp4" {
		t.Errorf("status = %q, output = %q, want completed a.mp4", done.Status, done.Result.OutputS3Path)
	}
	if done.LockedBy != nil || done.LockedUntil != nil {
		t.Errorf("lease = %v/%v, want released", done.LockedBy, done.LockedUntil)
	}

	if ok, err := testStorage.Fail(ctx, job.Id, ownerA, "late failure"); err != nil || ok {
		t.Errorf("fail after complete: ok=%v err=%v, want false", ok, err)
	}
}

func TestClaimUncleaned_TakesJobsWhoseObjectsAreDue(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	reserve := func(id uuid.UUID, path string, export bool) {
		t.Helper()
		if err := testObjects.Reserve(ctx, id, path, export); err != nil {
			t.Fatalf("reserve: %v", err)
		}
	}
	complete := func(j *entity.FfmpegJob) {
		t.Helper()
		if ok, err := testStorage.Complete(ctx, j.Id, ownerA, result("a.mp4")); err != nil || !ok {
			t.Fatalf("complete: ok=%v err=%v", ok, err)
		}
	}

	expired := createJob(t, ownerA, ttl)
	reserve(expired.Id, "expired/out.mp4", true)
	complete(expired)
	ageJob(t, expired.Id)

	fresh := createJob(t, ownerA, ttl) // only exports, not due yet
	reserve(fresh.Id, "fresh/out.mp4", true)
	complete(fresh)

	withInternal := createJob(t, ownerA, ttl) // internal objects go at once
	reserve(withInternal.Id, "internal/tmp.bin", false)
	reserve(withInternal.Id, "internal/out.mp4", true)
	complete(withInternal)

	failed := createJob(t, ownerA, ttl) // a failed job's exports go at once
	reserve(failed.Id, "failed/out.mp4", true)
	if ok, err := testStorage.Fail(ctx, failed.Id, ownerA, "boom"); err != nil || !ok {
		t.Fatalf("fail: ok=%v err=%v", ok, err)
	}

	neverExpires := createJob(t, ownerA, -1)
	reserve(neverExpires.Id, "never/out.mp4", true)
	complete(neverExpires)
	ageJob(t, neverExpires.Id)

	running := createJob(t, ownerA, ttl)
	ageJob(t, running.Id)

	claimed, err := testStorage.ClaimUncleaned(ctx, ownerB, lease, 10)
	if err != nil {
		t.Fatalf("claim uncleaned: %v", err)
	}
	got := map[uuid.UUID]bool{}
	for _, c := range claimed {
		got[c.Id] = c.ExportDue
	}
	want := map[uuid.UUID]bool{expired.Id: true, withInternal.Id: false, failed.Id: true}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("claimed (id -> exportDue) = %v, want %v", got, want)
	}

	// Cleaned once nothing is reserved; a job with exports left stays uncleaned.
	markDeleted(t, withInternal.Id, false)
	markDeleted(t, expired.Id, true)
	for _, id := range []uuid.UUID{withInternal.Id, expired.Id} {
		if ok, err := testStorage.FinishCleanup(ctx, id, ownerB); err != nil || !ok {
			t.Fatalf("finish cleanup: ok=%v err=%v", ok, err)
		}
	}
	if j := getJob(t, expired.Id); !j.Cleaned || j.Status != entity.JobStatusCompleted {
		t.Errorf("expired job = cleaned %v, status %q; want cleaned and still completed", j.Cleaned, j.Status)
	}
	if j := getJob(t, withInternal.Id); j.Cleaned {
		t.Error("a job whose exports are not due must not be cleaned")
	}

	claimed, err = testStorage.ClaimUncleaned(ctx, ownerA, lease, 10)
	if err != nil {
		t.Fatalf("claim uncleaned: %v", err)
	}
	for _, c := range claimed {
		if c.Id != failed.Id {
			t.Errorf("claimed %s again, want only the failed job (its lease was never finished)", c.Id)
		}
	}
}

func TestReserve_OnCleanedJob_MakesItUncleaned(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	job := createJob(t, ownerA, ttl)
	if ok, err := testStorage.Fail(ctx, job.Id, ownerA, "boom"); err != nil || !ok {
		t.Fatalf("fail: ok=%v err=%v", ok, err)
	}
	if _, err := testStorage.ClaimUncleaned(ctx, ownerB, lease, 10); err != nil {
		t.Fatal(err)
	}
	if ok, err := testStorage.FinishCleanup(ctx, job.Id, ownerB); err != nil || !ok || !getJob(t, job.Id).Cleaned {
		t.Fatalf("finish cleanup: ok=%v err=%v; want the job cleaned", ok, err)
	}

	// A late run uploads after the cleanup: the job must be cleaned again.
	if err := testObjects.Reserve(ctx, job.Id, "late/out.mp4", true); err != nil {
		t.Fatal(err)
	}
	if getJob(t, job.Id).Cleaned {
		t.Fatal("a job that reserved a new object must not stay cleaned")
	}
	claimed, err := testStorage.ClaimUncleaned(ctx, ownerB, lease, 10)
	if err != nil || len(claimed) != 1 || claimed[0].Id != job.Id || !claimed[0].ExportDue {
		t.Fatalf("claimed = %v, %v; want the job again with its exports due", claimed, err)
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
	if ok, err := testStorage.Complete(ctx, job.Id, ownerA, result("a.mp4")); err != nil || !ok {
		t.Fatalf("complete: ok=%v err=%v", ok, err)
	}
	ageJob(t, job.Id)

	// The cleanup lease of a finished job is released without touching attempts.
	if _, err := testStorage.ClaimUncleaned(ctx, ownerA, lease, 10); err != nil {
		t.Fatalf("claim uncleaned: %v", err)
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

	if ok, err := testStorage.Complete(ctx, job.Id, ownerA, slices); err != nil || !ok {
		t.Fatalf("complete: ok=%v err=%v", ok, err)
	}

	done := getJob(t, job.Id)
	if !reflect.DeepEqual(done.Result, slices) {
		t.Errorf("result = %+v, want %+v", done.Result, slices)
	}
}

func createPending(t *testing.T, id uuid.UUID) (*entity.FfmpegJob, bool) {
	t.Helper()
	job, created, err := testStorage.CreatePendingIdempotent(context.Background(), id, testRequest, ttl)
	if err != nil {
		t.Fatalf("create pending: %v", err)
	}
	return job, created
}

func TestCreatePendingIdempotent_StoresUnleasedReplyJob(t *testing.T) {
	resetState(t)
	id := uuid.New()

	job, created := createPending(t, id)

	if !created || job.Id != id || job.Status != entity.JobStatusCreated || !job.Reply || job.ReplySentAt != nil ||
		job.Attempts != 0 || job.LockedBy != nil {
		t.Fatalf("created = %v, job = %+v, want a new unleased reply job with no attempts", created, job)
	}

	claimed, err := testStorage.ClaimCreated(context.Background(), ownerA, lease, 10)
	if err != nil || len(claimed) != 1 || claimed[0].Id != id || claimed[0].Attempts != 1 || !claimed[0].Reply {
		t.Fatalf("claimed = %+v, err = %v, want the job claimed with its first attempt", claimed, err)
	}
}

func TestCreatePendingIdempotent_SameId_ReturnsExistingJob(t *testing.T) {
	resetState(t)
	id := uuid.New()
	createPending(t, id)
	if _, err := testStorage.ClaimCreated(context.Background(), ownerA, lease, 10); err != nil {
		t.Fatalf("claim: %v", err)
	}

	job, created := createPending(t, id)

	var count int64
	if err := testDb.Model(&entity.FfmpegJob{}).Count(&count).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	if created || job.Id != id || job.Attempts != 1 || job.LockedBy == nil || *job.LockedBy != ownerA || count != 1 {
		t.Fatalf("created = %v, job = %+v, rows = %d, want the existing job unchanged", created, job, count)
	}
}

func TestRequestReply_OnlyForFinishedJobs(t *testing.T) {
	resetState(t)
	job := createJob(t, ownerA, ttl)

	ok, err := testStorage.RequestReply(context.Background(), job.Id)
	if err != nil || ok {
		t.Fatalf("request reply on unfinished job: ok = %v, err = %v, want no change", ok, err)
	}

	if ok, err := testStorage.Complete(context.Background(), job.Id, ownerA, result("out")); err != nil || !ok {
		t.Fatalf("complete: ok = %v, err = %v", ok, err)
	}
	ok, err = testStorage.RequestReply(context.Background(), job.Id)
	if err != nil || !ok {
		t.Fatalf("request reply on finished job: ok = %v, err = %v", ok, err)
	}
	if got := getJob(t, job.Id); !got.Reply || got.ReplySentAt != nil {
		t.Fatalf("job = %+v, want a pending reply", got)
	}
}

func TestPendingReplies_ClaimedOnceAndMarkedSent(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	id := uuid.New()
	createPending(t, id)
	if _, err := testStorage.ClaimCreated(ctx, ownerA, lease, 10); err != nil {
		t.Fatalf("claim: %v", err)
	}

	pending, err := testStorage.ClaimPendingReplies(ctx, ownerA, lease, 10)
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending = %d, err = %v, want no reply for an unfinished job", len(pending), err)
	}

	if ok, err := testStorage.Fail(ctx, id, ownerA, "boom"); err != nil || !ok {
		t.Fatalf("fail: ok = %v, err = %v", ok, err)
	}
	// Another pod's lease blocks the claim.
	pending, err = testStorage.ClaimPendingReplies(ctx, ownerB, lease, 10)
	if err != nil || len(pending) != 1 || pending[0].Status != entity.JobStatusFailed {
		t.Fatalf("pending = %+v, err = %v, want the failed job", pending, err)
	}
	if again, err := testStorage.ClaimPendingReplies(ctx, ownerA, lease, 10); err != nil || len(again) != 0 {
		t.Fatalf("second claim = %d, err = %v, want none while leased", len(again), err)
	}
	if ok, err := testStorage.MarkReplySent(ctx, id, ownerA); err != nil || ok {
		t.Fatalf("mark sent by non-owner: ok = %v, err = %v, want no change", ok, err)
	}

	if ok, err := testStorage.MarkReplySent(ctx, id, ownerB); err != nil || !ok {
		t.Fatalf("mark sent: ok = %v, err = %v", ok, err)
	}
	got := getJob(t, id)
	if got.ReplySentAt == nil || got.LockedBy != nil {
		t.Fatalf("job = %+v, want the reply sent and the lease released", got)
	}
	if again, err := testStorage.ClaimPendingReplies(ctx, ownerA, lease, 10); err != nil || len(again) != 0 {
		t.Fatalf("claim after sent = %d, err = %v, want none", len(again), err)
	}
}
