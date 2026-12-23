package functional_test //nolint

import (
	"context"
	"database/sql"
	"errors"
	commonservice "github.com/fikohc/memelo/common/service"
	"testing"
	"time"

	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/storage"
	"github.com/google/uuid"
)

// These tests exercise the job storage SQL directly: leases, fencing,
// wake-ups, the inbox and the ledger. Their jobs are leased by test owners
// with expired leases where needed, so the app's engine leaves them alone
// only while they are leased; they wait (waiting = true) otherwise.

const (
	ownerA = "test-owner-a"
	ownerB = "test-owner-b"
	// expired takes a lease that is free again at once.
	expired = -time.Second
	held    = time.Minute
)

func newHeldJob(t *testing.T) *entity.Job {
	t.Helper()
	j := &entity.Job{
		Id:        uuid.New(),
		Type:      entity.JobTypeRecomputeItem,
		MediaType: entity.ImageMetadataType,
		Status:    entity.JobStatusSaving,
		Waiting:   true,
		RunAfter:  time.Now(),
		AccountId: uuid.New(),
		Params:    entity.JobParams{Recompute: &entity.RecomputeParams{}},
	}
	if _, created, err := testJobs.Create(context.Background(), j); err != nil || !created {
		t.Fatalf("create job: created = %v, err = %v", created, err)
	}
	return j
}

func lease(t *testing.T, id uuid.UUID, owner string, d time.Duration) *entity.Job {
	t.Helper()
	j, err := testJobs.TryLease(context.Background(), id, owner, d)
	if err != nil || j == nil {
		t.Fatalf("lease %s by %s: job = %v, err = %v", id, owner, j, err)
	}
	return j
}

func TestJobStorage_StaleLeaseHolder_WriteRejected(t *testing.T) {
	ctx := context.Background()
	j := newHeldJob(t)

	stale := lease(t, j.Id, ownerA, expired)
	current := lease(t, j.Id, ownerB, held)

	stale.Error = "written by a pod that lost its lease"
	if ok, err := testJobs.Write(ctx, storage.JobWrite{Job: stale, Owner: ownerA}); err != nil || ok {
		t.Fatalf("stale write: ok = %v, err = %v, want rejected", ok, err)
	}
	if ok, err := testJobs.Write(ctx, storage.JobWrite{Job: current, Owner: ownerB, Release: true}); err != nil || !ok {
		t.Fatalf("current write: ok = %v, err = %v, want applied", ok, err)
	}
	got, _ := testJobs.Get(ctx, j.Id)
	if got.Error != "" || got.Version != current.Version {
		t.Fatalf("job = error %q version %d, want the current holder's write (version %d)", got.Error, got.Version, current.Version)
	}
}

func TestJobStorage_SameOwnerReleased_OldVersionRejected(t *testing.T) {
	ctx := context.Background()
	j := newHeldJob(t)

	// The same pod leases the job twice, e.g. a stalled run and a new one.
	first := lease(t, j.Id, ownerA, expired)
	second := lease(t, j.Id, ownerA, held)

	if ok, _ := testJobs.Write(ctx, storage.JobWrite{Job: first, Owner: ownerA}); ok {
		t.Fatal("write of the first lease was applied, want it fenced by version")
	}
	if ok, _ := testJobs.Write(ctx, storage.JobWrite{Job: second, Owner: ownerA, Release: true}); !ok {
		t.Fatal("write of the second lease was rejected")
	}
}

func TestJobStorage_WakeUpDuringRelease_ReleaseFails(t *testing.T) {
	ctx := context.Background()
	j := newHeldJob(t)
	leased := lease(t, j.Id, ownerA, held)

	// A response arrives after the holder read the wake-up counter.
	if err := testJobs.Wake(ctx, j.Id); err != nil {
		t.Fatalf("wake: %v", err)
	}
	ok, err := testJobs.Release(ctx, j.Id, ownerA, leased.Version, true, leased.WakeSeq)
	if err != nil || ok {
		t.Fatalf("release with a stale wake-up counter: ok = %v, err = %v, want it refused", ok, err)
	}

	fresh, _ := testJobs.GetOwned(ctx, j.Id, ownerA)
	if fresh == nil {
		t.Fatal("holder lost the lease after the refused release")
	}
	ok, err = testJobs.Release(ctx, j.Id, ownerA, fresh.Version, true, fresh.WakeSeq)
	if err != nil || !ok {
		t.Fatalf("release with the fresh counter: ok = %v, err = %v", ok, err)
	}
	if got, _ := testJobs.Get(ctx, j.Id); !got.Waiting || got.LockedBy != nil {
		t.Fatalf("job = waiting %v locked by %v, want a released, waiting job", got.Waiting, got.LockedBy)
	}
}

func TestJobStorage_Receive_StoresOnceAndWakesJob(t *testing.T) {
	ctx := context.Background()
	j := newHeldJob(t)
	leased := lease(t, j.Id, ownerA, held)

	req := entity.JobRequest{
		Id: uuid.New(), JobId: j.Id, Status: leased.Status, Kind: "convert", Attempt: 1,
		State: entity.JobRequestPending, Payload: entity.FfmpegRequest{Action: entity.FfmpegActionConvertToMp4},
	}
	if ok, err := testJobs.Write(ctx, storage.JobWrite{Job: leased, Owner: ownerA, NewRequests: []entity.JobRequest{req}}); !ok || err != nil {
		t.Fatalf("write request: ok = %v, err = %v", ok, err)
	}
	if ok, _ := testJobs.Release(ctx, j.Id, ownerA, leased.Version, true, leased.WakeSeq); !ok {
		t.Fatal("release waiting failed")
	}

	resp := &entity.FfmpegResponse{State: entity.FfmpegResponseDone, OutputS3Path: "out.mp4"}
	jobId, ok, err := testJobs.Receive(ctx, req.Id, resp)
	if err != nil || !ok || jobId != j.Id {
		t.Fatalf("receive: job = %s, ok = %v, err = %v", jobId, ok, err)
	}
	if _, ok, _ := testJobs.Receive(ctx, req.Id, resp); ok {
		t.Fatal("a redelivered response was stored again")
	}
	if _, ok, _ := testJobs.Receive(ctx, uuid.New(), resp); ok {
		t.Fatal("a response of an unknown request was stored")
	}

	got, _ := testJobs.Get(ctx, j.Id)
	if got.Waiting || got.WakeSeq != leased.WakeSeq+1 {
		t.Fatalf("job = waiting %v wake seq %d, want woken up once", got.Waiting, got.WakeSeq)
	}
	reqs, _ := testJobs.ListRequests(ctx, j.Id)
	if len(reqs) != 1 || reqs[0].State != entity.JobRequestReceived || reqs[0].Response.OutputS3Path != "out.mp4" {
		t.Fatalf("requests = %+v, want one received with its response", reqs)
	}
	// Keep the woken test job away from the app's engine.
	lease(t, j.Id, ownerB, held)
}

func TestJobStorage_Reserve_PathOfAnotherJobRejected(t *testing.T) {
	ctx := context.Background()
	a, b := newHeldJob(t), newHeldJob(t)
	path := commonservice.JobObjectPath(a.Id, "x.jpg")

	if err := testObjects.Reserve(ctx, a.Id, entity.BucketTemp, path, false); err != nil {
		t.Fatalf("reserve: %v", err)
	}
	if err := testObjects.Reserve(ctx, a.Id, entity.BucketTemp, path, false); err != nil {
		t.Fatalf("reserve again by the owner: %v", err)
	}
	if err := testObjects.Reserve(ctx, b.Id, entity.BucketTemp, path, false); !errors.Is(err, storage.ErrObjectOwnedByOtherJob) {
		t.Fatalf("reserve by another job: err = %v, want ErrObjectOwnedByOtherJob", err)
	}
}

func TestJobStorage_Reserve_OnCleanedJob_MakesItUncleaned(t *testing.T) {
	ctx := context.Background()
	j := newHeldJob(t)
	// A finished, cleaned job, as after the scheduler's cleanup.
	if err := execErr(testDb.Exec("UPDATE job SET status = $1, cleaned = true WHERE id = $2", entity.JobStatusFailed, j.Id)); err != nil {
		t.Fatal(err)
	}

	// A late run reserves an object after the cleanup.
	if err := testObjects.Reserve(ctx, j.Id, entity.BucketTemp, commonservice.JobObjectPath(j.Id, "late.jpg"), false); err != nil {
		t.Fatalf("reserve: %v", err)
	}
	var cleaned bool
	if err := testDb.QueryRow("SELECT cleaned FROM job WHERE id = $1", j.Id).Scan(&cleaned); err != nil {
		t.Fatal(err)
	}
	if cleaned {
		t.Error("a job that reserved a new object must not stay cleaned: its cleanup would never delete it")
	}
}

func execErr(_ sql.Result, err error) error { return err }
