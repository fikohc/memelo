package functional_test //nolint

import (
	"context"
	commonservice "github.com/fikohc/memelo/common/service"
	"strings"
	"testing"
	"time"

	v1 "github.com/fikohc/memelo/gen/proto/v1"
	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/service/job"
	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"
)

// createJobOf returns the create_meme job that produced (or found as a
// duplicate) meme memeId; for duplicates the latest one.
func createJobOf(t *testing.T, memeId string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	err := testDb.QueryRow(`SELECT id FROM job WHERE type = 'create_meme' AND result->>'MemeId' = $1 ORDER BY created_at DESC LIMIT 1`, memeId).Scan(&id)
	if err != nil {
		t.Fatalf("find job of meme %s: %v", memeId, err)
	}
	return id
}

// waitCleaned waits until the scheduler deleted the job's owned objects.
func waitCleaned(t *testing.T, id uuid.UUID) *entity.Job {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		j, err := testJobs.Get(context.Background(), id)
		if err != nil {
			t.Fatalf("get job %s: %v", id, err)
		}
		if j.Status.Terminal() && j.Cleaned {
			return j
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("job %s was not cleaned in time", id)
	return nil
}

func ledger(t *testing.T, id uuid.UUID) map[string]string {
	t.Helper()
	rows, err := testDb.Query(`SELECT bucket || ':' || path, state FROM job_object WHERE job_id = $1`, id)
	if err != nil {
		t.Fatalf("query ledger: %v", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var key, state string
		if err := rows.Scan(&key, &state); err != nil {
			t.Fatalf("scan ledger: %v", err)
		}
		out[key] = state
	}
	return out
}

func objectsUnder(t *testing.T, bucket, prefix string) []string {
	t.Helper()
	var keys []string
	for obj := range testMinioClient.ListObjects(context.Background(), bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
		if obj.Err != nil {
			t.Fatalf("list %s/%s: %v", bucket, prefix, obj.Err)
		}
		keys = append(keys, obj.Key)
	}
	return keys
}

func requestStates(t *testing.T, id uuid.UUID) map[string][]string {
	t.Helper()
	reqs, err := testJobs.ListRequests(context.Background(), id)
	if err != nil {
		t.Fatalf("list requests: %v", err)
	}
	out := map[string][]string{}
	for _, r := range reqs {
		out[r.Kind] = append(out[r.Kind], string(r.State))
	}
	return out
}

func TestCreateMemeJob_DeletesOwnedTempObjects_KeepsMemeObjects(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	acct := accountID("f001")

	resp, err := testClient().CreateMemeFromBytes(ctx, acct, minimalJPEG(1))
	if err != nil {
		t.Fatalf("create meme: %v", err)
	}
	id := createJobOf(t, resp.GetResult().GetId())
	j := waitCleaned(t, id)

	if j.Status != entity.JobStatusDone {
		t.Fatalf("status = %s, want done", j.Status)
	}
	if left := objectsUnder(t, testTempBucket, commonservice.JobObjectPath(id, "")); len(left) != 0 {
		t.Fatalf("temp objects of the job left after cleanup: %v", left)
	}
	if kept := objectsUnder(t, testMediaBucket, j.Data.S3Id.String()+"/"); len(kept) != 2 {
		t.Fatalf("media objects = %v, want original and thumbnail kept", kept)
	}
	l := ledger(t, id)
	media, temp := 0, 0
	for key, state := range l {
		switch {
		case strings.HasPrefix(key, "media:"):
			media++
			if state != string(entity.JobObjectReleased) {
				t.Errorf("%s is %s, want released to the meme", key, state)
			}
		default:
			temp++
			if state != string(entity.JobObjectDeleted) {
				t.Errorf("%s is %s, want deleted", key, state)
			}
		}
	}
	// jpeg, thumbnail; the input is the caller's
	if media != 2 || temp != 2 {
		t.Fatalf("ledger = %v, want 2 media and 2 temp objects", l)
	}
}

func TestCreateMemeJob_Duplicate_LeavesNothingBehind(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	c := testClient()
	acct := accountID("f002")

	first, err := c.CreateMemeFromBytes(ctx, acct, minimalJPEG(1))
	if err != nil {
		t.Fatalf("create meme: %v", err)
	}
	second, err := c.CreateMemeFromBytes(ctx, acct, minimalJPEG(1))
	if err != nil {
		t.Fatalf("create duplicate: %v", err)
	}
	if second.GetStatus() != v1.CreateMemeStatus_STATUS_DUPLICATE || second.GetResult().GetId() != first.GetResult().GetId() {
		t.Fatalf("second = %s %s, want a duplicate of %s", second.GetStatus(), second.GetResult().GetId(), first.GetResult().GetId())
	}

	id := createJobOf(t, first.GetResult().GetId())
	j := waitCleaned(t, id)
	if j.Status != entity.JobStatusDuplicate {
		t.Fatalf("status = %s, want duplicate", j.Status)
	}
	for key, state := range ledger(t, id) {
		if strings.HasPrefix(key, "media:") || state != string(entity.JobObjectDeleted) {
			t.Errorf("ledger %s is %s, want only deleted temp objects", key, state)
		}
	}
	if left := objectsUnder(t, testTempBucket, commonservice.JobObjectPath(id, "")); len(left) != 0 {
		t.Fatalf("temp objects left after cleanup: %v", left)
	}
}

func TestCreateVideoJob_FansOutFfmpegRequestsAndJoins(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	acct := accountID("f003")
	testMockEmb.SetVideoEmbeddingsPerCall(1)

	resp, err := testClient().CreateVideoFromBytes(ctx, acct, minimalMP4(t, 1))
	if err != nil {
		t.Fatalf("create video: %v", err)
	}
	if resp.GetStatus() != v1.CreateMemeStatus_STATUS_NEW || resp.GetResult().GetImageThumbnail() == nil {
		t.Fatalf("response = %v, want a new video meme with a thumbnail", resp)
	}

	for _, action := range []entity.FfmpegAction{entity.FfmpegActionConvertToMp4, entity.FfmpegActionSliceVideo, entity.FfmpegActionExtractThumbnail} {
		if n := testFfmpeg.Sent(action); n != 1 {
			t.Errorf("%s sent %d times, want 1", action, n)
		}
	}
	id := createJobOf(t, resp.GetResult().GetId())
	got := requestStates(t, id)
	for _, kind := range []string{"convert", "slice", "thumbnail"} {
		if len(got[kind]) != 1 || got[kind][0] != string(entity.JobRequestApplied) {
			t.Errorf("%s requests = %v, want one applied", kind, got[kind])
		}
	}
	j := waitCleaned(t, id)
	if j.Data.OriginalSize.Width == 0 || j.Data.ThumbnailSize.Width == 0 || len(j.Data.Slices) == 0 {
		t.Fatalf("data = %+v, want sizes and slices from the ffmpeg results", j.Data)
	}
}

func TestCreateVideoJob_FfmpegFails_RetriedThenFailed(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	acct := accountID("f004")
	testFfmpeg.Fail(entity.FfmpegActionConvertToMp4)

	if _, err := testClient().CreateVideoFromBytes(ctx, acct, minimalMP4(t, 2)); err == nil {
		t.Fatal("create video succeeded, want it to fail")
	}
	// MaxRequestAttempts = 2
	if n := testFfmpeg.Sent(entity.FfmpegActionConvertToMp4); n != 2 {
		t.Fatalf("convert sent %d times, want 2 attempts", n)
	}

	var id uuid.UUID
	err := testDb.QueryRow(`SELECT id FROM job WHERE type = 'create_meme' AND account_id = $1`, acct).Scan(&id)
	if err != nil {
		t.Fatalf("find job: %v", err)
	}
	j := waitCleaned(t, id)
	if j.Status != entity.JobStatusFailed || !strings.Contains(j.Error, "convert request failed after 2 attempts") {
		t.Fatalf("job = %s %q, want failed after 2 convert attempts", j.Status, j.Error)
	}
	if got := requestStates(t, id)["convert"]; len(got) != 2 {
		t.Fatalf("convert requests = %v, want 2 attempts", got)
	}
	if left := objectsUnder(t, testTempBucket, commonservice.JobObjectPath(id, "")); len(left) != 0 {
		t.Fatalf("temp objects of the failed job left: %v", left)
	}
}

func TestRecomputeJob_ItemsCleanTheirCopies_KeepStoredMedia(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	c := testClient()
	acct := accountID("f005")

	meme, err := c.CreateMemeFromBytes(ctx, acct, minimalJPEG(3))
	if err != nil {
		t.Fatalf("create meme: %v", err)
	}
	created := waitCleaned(t, createJobOf(t, meme.GetResult().GetId()))

	rj, err := c.StartRecompute(ctx, &v1.RecomputeRequest{Options: &v1.RecomputeOptions{ComputeExtractor: true, UpdateStorageItems: true}})
	if err != nil {
		t.Fatalf("start recompute: %v", err)
	}
	status := waitForRecompute(t, ctx, c, rj.GetJobId(), 30*time.Second)
	if status.GetState() != v1.RecomputeJobStatus_STATE_DONE || status.GetTotal() != 1 || status.GetProcessed() != 1 {
		t.Fatalf("status = %v, want one item done", status)
	}

	children, err := testJobs.ListChildren(ctx, uuid.MustParse(rj.GetJobId()))
	if err != nil || len(children) != 1 {
		t.Fatalf("children = %d (%v), want 1", len(children), err)
	}
	item := waitCleaned(t, children[0].Id)
	for key, state := range ledger(t, item.Id) {
		if strings.HasPrefix(key, "media:") || state != string(entity.JobObjectDeleted) {
			t.Errorf("ledger %s is %s, want only deleted temp objects", key, state)
		}
	}
	if kept := objectsUnder(t, testMediaBucket, created.Data.S3Id.String()+"/"); len(kept) != 2 {
		t.Fatalf("media objects = %v, want the recomputed meme's objects kept", kept)
	}
}

func TestSubmit_SameJobIdTwice_CreatesOneJob(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	acct := uuid.MustParse(accountID("f006"))

	path := "caller-input.jpg"
	if _, err := testMinioClient.PutObject(ctx, testTempBucket, path, strings.NewReader(string(minimalJPEG(4))), -1, minio.PutObjectOptions{}); err != nil {
		t.Fatalf("put input: %v", err)
	}
	nj := job.NewJob{Job: entity.Job{
		Id:        uuid.New(),
		Type:      entity.JobTypeCreateMeme,
		MediaType: entity.ImageMetadataType,
		AccountId: acct,
		Params:    entity.JobParams{CreateMeme: &entity.CreateMemeParams{InputS3Path: path}},
		Reply:     true,
	}}
	if _, created, err := testEngine.Submit(ctx, nj); err != nil || !created {
		t.Fatalf("first submit: created = %v, err = %v", created, err)
	}
	if _, created, err := testEngine.Submit(ctx, nj); err != nil || created {
		t.Fatalf("second submit: created = %v, err = %v, want the existing job", created, err)
	}

	j := waitCleaned(t, nj.Job.Id)
	if j.Status != entity.JobStatusDone {
		t.Fatalf("status = %s (%s), want done", j.Status, j.Error)
	}
	var n int
	if err := testDb.QueryRow(`SELECT count(*) FROM job WHERE account_id = $1`, acct).Scan(&n); err != nil || n != 1 {
		t.Fatalf("jobs = %d (%v), want 1", n, err)
	}
	// The caller's input is never the job's.
	if kept := objectsUnder(t, testTempBucket, path); len(kept) != 1 {
		t.Fatalf("caller input = %v, want it kept", kept)
	}
}

func TestCreateMemeJob_TransientLlmError_RetriedAndSucceeds(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	testMockEx.FailNext(1)

	resp, err := testClient().CreateMemeFromBytes(ctx, accountID("f007"), minimalJPEG(5))
	if err != nil {
		t.Fatalf("create meme: %v", err)
	}
	if resp.GetStatus() != v1.CreateMemeStatus_STATUS_NEW || testMockEx.CallCount() != 2 {
		t.Fatalf("status = %s, extractor calls = %d, want a new meme after one retry", resp.GetStatus(), testMockEx.CallCount())
	}
}

func TestCreateMemeJob_LlmKeepsFailing_FailsAfterMaxAttempts(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	acct := accountID("f008")
	testMockEx.FailNext(100)

	if _, err := testClient().CreateMemeFromBytes(ctx, acct, minimalJPEG(6)); err == nil {
		t.Fatal("create meme succeeded, want it to fail")
	}
	// MaxAttempts = 2
	if n := testMockEx.CallCount(); n != 2 {
		t.Fatalf("extractor calls = %d, want 2 attempts", n)
	}
	var id uuid.UUID
	if err := testDb.QueryRow(`SELECT id FROM job WHERE account_id = $1`, acct).Scan(&id); err != nil {
		t.Fatalf("find job: %v", err)
	}
	j := waitCleaned(t, id)
	if j.Status != entity.JobStatusFailed || !strings.HasPrefix(j.Error, "extracting:") {
		t.Fatalf("job = %s %q, want failed in extracting", j.Status, j.Error)
	}
	for key, state := range ledger(t, id) {
		if strings.HasPrefix(key, "media:") || state != string(entity.JobObjectDeleted) {
			t.Errorf("ledger %s is %s, want only deleted temp objects", key, state)
		}
	}
}
