package functional_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fikohc/memelo/webapp/entity"
	"github.com/fikohc/memelo/webapp/service"
	webstorage "github.com/fikohc/memelo/webapp/storage"
	"github.com/google/uuid"
)

func TestCreateImage_DoneWithMeme_UploadDeleted(t *testing.T) {
	ctx := context.Background()
	memeId := uuid.New()
	path, token := upload(t, "image/jpeg")
	testStorage.Set(path, storedAs(entity.ResponseStateDone, memeId))

	jobId, err := testMemeJobs.SubmitCreate(ctx, testUser, token)
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	id := parseId(t, jobId)
	j := waitFinished(t, id)

	if j.Status != entity.JobStatusDone || j.MemeId == nil || *j.MemeId != memeId || j.Duplicate {
		t.Fatalf("job = %s meme %v duplicate %v error %q; want done with meme %s", j.Status, j.MemeId, j.Duplicate, j.Error, memeId)
	}
	sent := testStorage.Sent(path)
	if len(sent) != 1 || sent[0].Type != entity.JobTypeCreateMeme || sent[0].MediaType != entity.MediaTypeImage || !sent[0].InputExisted {
		t.Fatalf("requests = %+v, want one create_meme request for the image, sent while the upload existed", sent)
	}
	got, err := testMemeJobs.GetJob(ctx, testUser, jobId)
	if err != nil || !got.Done || got.Failed || got.MemeId != memeId.String() || got.Meme == nil || got.Meme.Id != memeId.String() {
		t.Fatalf("GetJob = %+v, %v; want done with the meme", got, err)
	}
	if cleaned, left, state := waitCleaned(t, id, path); !cleaned || left || state != "deleted" {
		t.Errorf("cleaned = %v, upload left = %v, ledger = %s; the job owns the upload and deletes it once done", cleaned, left, state)
	}
}

func TestCreateVideo_SentAsVideo(t *testing.T) {
	path, token := upload(t, "video/mp4")
	testStorage.Set(path, storedAs(entity.ResponseStateDone, uuid.New()))

	jobId, err := testMemeJobs.SubmitCreate(context.Background(), testUser, token)
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	j := waitFinished(t, parseId(t, jobId))
	if sent := testStorage.Sent(path); j.Status != entity.JobStatusDone || len(sent) != 1 || sent[0].MediaType != entity.MediaTypeVideo {
		t.Fatalf("job = %s, requests = %+v; want done, sent as video", j.Status, sent)
	}
}

func TestCreate_Duplicate(t *testing.T) {
	ctx := context.Background()
	existing := uuid.New()
	path, token := upload(t, "image/png")
	testStorage.Set(path, storedAs(entity.ResponseStateDuplicate, existing))

	jobId, err := testMemeJobs.SubmitCreate(ctx, testUser, token)
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	waitFinished(t, parseId(t, jobId))
	got, err := testMemeJobs.GetJob(ctx, testUser, jobId)
	if err != nil || !got.Done || !got.Duplicate || got.MemeId != existing.String() || got.Meme == nil {
		t.Fatalf("GetJob = %+v, %v; want done, duplicate of %s", got, err, existing)
	}
}

func TestStorageFailed_JobFailedWithError_UploadDeleted(t *testing.T) {
	ctx := context.Background()
	path, token := upload(t, "image/jpeg")
	testStorage.Set(path, func(sentRequest) *entity.JobResponse {
		return &entity.JobResponse{State: entity.ResponseStateFailed, Error: "unsupported image"}
	})

	jobId, err := testMemeJobs.SubmitCreate(ctx, testUser, token)
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	id := parseId(t, jobId)
	j := waitFinished(t, id)
	if j.Status != entity.JobStatusFailed || j.Error != "storage failed: unsupported image" {
		t.Fatalf("job = %s %q, want failed with storage's error", j.Status, j.Error)
	}
	got, err := testMemeJobs.GetJob(ctx, testUser, jobId)
	if err != nil || got.Done || !got.Failed || got.Meme != nil || got.Error != j.Error {
		t.Fatalf("GetJob = %+v, %v; want failed with the error", got, err)
	}
	if cleaned, left, state := waitCleaned(t, id, path); !cleaned || left || state != "deleted" {
		t.Errorf("cleaned = %v, upload left = %v, ledger = %s; a failed job deletes its upload too", cleaned, left, state)
	}
}

func TestUpdateMedia_Thumbnail_Done(t *testing.T) {
	ctx := context.Background()
	memeId := uuid.New()
	testProxy.AddVideo(memeId)
	path, token := upload(t, "image/jpeg")
	testStorage.Set(path, storedAs(entity.ResponseStateDone, memeId))

	jobId, err := testMemeJobs.SubmitUpdateMedia(ctx, testUser, memeId.String(), "thumbnail", token)
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	id := parseId(t, jobId)
	j := waitFinished(t, id)
	if j.Status != entity.JobStatusDone || j.Type != entity.JobTypeUpdateMedia {
		t.Fatalf("job = %s %s %q, want a done update_media job", j.Type, j.Status, j.Error)
	}
	sent := testStorage.Sent(path)
	if len(sent) != 1 || sent[0].Type != entity.JobTypeUpdateMedia || sent[0].Field != entity.MediaFieldThumbnail ||
		sent[0].MediaType != entity.MediaTypeVideo || sent[0].MemeId == nil || *sent[0].MemeId != memeId {
		t.Fatalf("requests = %+v, want one update_media of the video meme's thumbnail", sent)
	}
	if cleaned, left, state := waitCleaned(t, id, path); !cleaned || left || state != "deleted" {
		t.Errorf("cleaned = %v, upload left = %v, ledger = %s", cleaned, left, state)
	}
}

func TestUpdateMedia_Rejected(t *testing.T) {
	ctx := context.Background()
	missing := uuid.New()
	testProxy.Remove(missing)
	_, token := upload(t, "image/jpeg")

	if _, err := testMemeJobs.SubmitUpdateMedia(ctx, testUser, uuid.NewString(), "audio", token); !errors.Is(err, service.ErrInvalidRequest) {
		t.Errorf("bad field: err = %v, want invalid request", err)
	}
	if _, err := testMemeJobs.SubmitUpdateMedia(ctx, testUser, "not-a-uuid", "original", token); !errors.Is(err, service.ErrInvalidRequest) {
		t.Errorf("bad meme id: err = %v, want invalid request", err)
	}
	if _, err := testMemeJobs.SubmitUpdateMedia(ctx, testUser, missing.String(), "original", token); err == nil {
		t.Error("missing meme: want an error")
	}
	if _, err := testMemeJobs.SubmitCreate(ctx, testUser, "garbage"); !errors.Is(err, service.ErrInvalidToken) {
		t.Errorf("bad token: err = %v, want invalid token", err)
	}
}

func TestSameTokenTwice_OneJob(t *testing.T) {
	ctx := context.Background()
	path, token := upload(t, "image/jpeg")
	testStorage.Set(path, storedAs(entity.ResponseStateDone, uuid.New()))

	first, err := testMemeJobs.SubmitCreate(ctx, testUser, token)
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	waitFinished(t, parseId(t, first))
	second, err := testMemeJobs.SubmitCreate(ctx, testUser, token)
	if err != nil || second != first {
		t.Fatalf("second submit = %s, %v; want the same job %s", second, err, first)
	}
	if sent := testStorage.Sent(path); len(sent) != 1 {
		t.Fatalf("requests = %d, want one", len(sent))
	}
}

func TestGetJob_OtherAccountOrUnknown_NotFound(t *testing.T) {
	ctx := context.Background()
	path, token := upload(t, "image/jpeg")
	testStorage.Set(path, storedAs(entity.ResponseStateDone, uuid.New()))
	jobId, err := testMemeJobs.SubmitCreate(ctx, testUser, token)
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	other := service.Principal{UserId: uuid.New(), AccountId: uuid.New(), Username: "other"}
	for name, c := range map[string]struct {
		p  service.Principal
		id string
	}{
		"other account": {other, jobId},
		"unknown job":   {testUser, uuid.NewString()},
		"not an id":     {testUser, "x"},
	} {
		if _, err := testMemeJobs.GetJob(ctx, c.p, c.id); !errors.Is(err, service.ErrJobNotFound) {
			t.Errorf("%s: err = %v, want not found", name, err)
		}
	}
}

func TestUnansweredRequest_ResentWithSameId(t *testing.T) {
	memeId := uuid.New()
	path, token := upload(t, "image/jpeg")
	var answered atomic.Int32
	testStorage.Set(path, func(sentRequest) *entity.JobResponse {
		if answered.Add(1) < 2 {
			return nil // the first request gets lost
		}
		return &entity.JobResponse{State: entity.ResponseStateDone, MemeId: &memeId}
	})

	jobId, err := testMemeJobs.SubmitCreate(context.Background(), testUser, token)
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	j := waitFinished(t, parseId(t, jobId))
	if j.Status != entity.JobStatusDone {
		t.Fatalf("job = %s %q, want done after a re-send", j.Status, j.Error)
	}
	if sent := testStorage.Sent(path); len(sent) != 2 || sent[0].RequestId != sent[1].RequestId {
		t.Fatalf("requests = %+v, want the same request sent twice", sent)
	}
}

func TestDuplicateResponse_Ignored(t *testing.T) {
	ctx := context.Background()
	memeId := uuid.New()
	path, token := upload(t, "image/jpeg")
	testStorage.Set(path, storedAs(entity.ResponseStateDone, memeId))
	jobId, err := testMemeJobs.SubmitCreate(ctx, testUser, token)
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	id := parseId(t, jobId)
	waitFinished(t, id)
	req := testStorage.Sent(path)[0].RequestId

	// Kafka redelivers the answer after the job finished.
	if err := testEngine.HandleResponse(ctx, req, &entity.JobResponse{State: entity.ResponseStateFailed, Error: "late"}); err != nil {
		t.Fatalf("handle: %v", err)
	}
	time.Sleep(300 * time.Millisecond)
	j, _ := testJobs.Get(ctx, id)
	if j.Status != entity.JobStatusDone || j.Error != "" {
		t.Fatalf("job = %s %q, want unchanged", j.Status, j.Error)
	}
}

func TestOverdueJob_Failed(t *testing.T) {
	path, token := upload(t, "image/jpeg")
	testStorage.Set(path, nil) // storage never answers

	jobId, err := testMemeJobs.SubmitCreate(context.Background(), testUser, token)
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	id := parseId(t, jobId)
	waitFor(t, id, "waiting for storage", func(j *entity.Job) bool { return j.Status == entity.JobStatusStoring && j.Waiting })
	if _, err := testDb.Exec(`UPDATE webapp_job SET deadline = now() - interval '1 second' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	j := waitFinished(t, id)
	if j.Status != entity.JobStatusFailed || j.Error != "timed out in storing" || j.RequestId != nil {
		t.Fatalf("job = %s %q request %v, want failed: timed out, request dropped", j.Status, j.Error, j.RequestId)
	}
	if cleaned, left, state := waitCleaned(t, id, path); !cleaned || left || state != "deleted" {
		t.Errorf("cleaned = %v, upload left = %v, ledger = %s", cleaned, left, state)
	}
}

func TestUploadOwnedByOtherJob_Failed(t *testing.T) {
	ctx := context.Background()
	memeId := uuid.New()
	path, token := upload(t, "image/jpeg")
	testStorage.Set(path, storedAs(entity.ResponseStateDone, memeId))
	first, err := testMemeJobs.SubmitCreate(ctx, testUser, token)
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	waitFinished(t, parseId(t, first))

	// The same upload for a media update: a job of its own, but the upload
	// is the create job's.
	second, err := testMemeJobs.SubmitUpdateMedia(ctx, testUser, memeId.String(), "original", token)
	if err != nil {
		t.Fatalf("submit update: %v", err)
	}
	j := waitFinished(t, parseId(t, second))
	if j.Status != entity.JobStatusFailed || j.Error != "the upload belongs to another job" {
		t.Fatalf("job = %s %q, want failed: upload owned by another job", j.Status, j.Error)
	}
}

func TestStaleLeaseHolder_WriteRejected(t *testing.T) {
	ctx := context.Background()
	later := time.Now().Add(time.Hour)
	j := &entity.Job{
		Id: uuid.New(), Type: entity.JobTypeCreateMeme, MediaType: entity.MediaTypeImage, Status: entity.JobStatusNew,
		AccountId: testUser.AccountId, InputS3Path: "uploads/stale.jpg", RunAfter: later, Deadline: &later,
	}
	if _, created, err := testJobs.Create(ctx, j); err != nil || !created {
		t.Fatalf("create: %v", err)
	}
	stale, err := testJobs.TryLease(ctx, j.Id, "pod-a", -time.Second)
	if err != nil || stale == nil {
		t.Fatalf("lease a: %v", err)
	}
	current, err := testJobs.TryLease(ctx, j.Id, "pod-b", time.Minute)
	if err != nil || current == nil {
		t.Fatalf("lease b after a's lease expired: %v", err)
	}
	stale.Error = "stale write"
	if ok, err := testJobs.Write(ctx, webstorage.JobWrite{Job: stale, Owner: "pod-a"}); err != nil || ok {
		t.Fatalf("stale write: ok = %v, err = %v; want rejected", ok, err)
	}
	if ok, err := testJobs.Write(ctx, webstorage.JobWrite{Job: current, Owner: "pod-b", Release: true}); err != nil || !ok {
		t.Fatalf("current write: ok = %v, err = %v", ok, err)
	}
	got, _ := testJobs.Get(ctx, j.Id)
	if got.Error == "stale write" || got.LockedBy != nil {
		t.Fatalf("job = %q locked by %v", got.Error, got.LockedBy)
	}
}

// A job runs as the user's own account and records the user; the meme a
// media or recompute job changes is looked up in the user's account only.
func TestJobs_RunAsTheUsersOwnAccount(t *testing.T) {
	ctx := context.Background()
	path, token := upload(t, "image/jpeg")
	testStorage.Set(path, storedAs(entity.ResponseStateDone, uuid.New()))
	jobId, err := testMemeJobs.SubmitCreate(ctx, testUser, token)
	if err != nil {
		t.Fatalf("submit create: %v", err)
	}
	j := waitFinished(t, parseId(t, jobId))
	if j.AccountId != testUser.AccountId || j.UserId == nil || *j.UserId != testUser.UserId {
		t.Errorf("create job account %s user %v, want %s and %s", j.AccountId, j.UserId, testUser.AccountId, testUser.UserId)
	}
	if sent := testStorage.Sent(path); len(sent) != 1 || sent[0].AccountId != testUser.AccountId {
		t.Errorf("requests = %+v, want one sent as the user's account", sent)
	}
	var stored uuid.UUID
	if err := testDb.QueryRow("SELECT user_id FROM webapp_job WHERE id = $1", j.Id).Scan(&stored); err != nil || stored != testUser.UserId {
		t.Errorf("stored user_id = %s (%v), want %s", stored, err, testUser.UserId)
	}

	own := []string{testUser.AccountId.String()}
	memeId := uuid.New()
	path, token = upload(t, "image/jpeg")
	testStorage.Set(path, storedAs(entity.ResponseStateDone, memeId))
	if _, err := testMemeJobs.SubmitUpdateMedia(ctx, testUser, memeId.String(), "original", token); err != nil {
		t.Fatalf("submit update media: %v", err)
	}
	if got := testProxy.LastGetIds(); len(got) != 1 || got[0] != own[0] {
		t.Errorf("update media looked the meme up in %v, want %v", got, own)
	}
	jobId, err = testMemeJobs.SubmitRecompute(ctx, testUser, memeId.String())
	if err != nil {
		t.Fatalf("submit recompute: %v", err)
	}
	if got := testProxy.LastGetIds(); len(got) != 1 || got[0] != own[0] {
		t.Errorf("recompute looked the meme up in %v, want %v", got, own)
	}
	j, err = testJobs.Get(ctx, parseId(t, jobId))
	if err != nil || j.UserId == nil || *j.UserId != testUser.UserId || j.AccountId != testUser.AccountId {
		t.Errorf("recompute job = %+v (%v), want the user's", j, err)
	}
}
