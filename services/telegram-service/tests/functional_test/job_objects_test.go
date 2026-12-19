package functional_test //nolint

import (
	"context"
	"strings"
	"testing"
	"time"

	commonservice "github.com/fikohc/memelo/common/service"
	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"
)

// finishedJobWithUpload stores a job that finished long ago and still owns
// an upload. It is leased to another pod, so the running scheduler leaves it
// alone until the test releases it.
func finishedJobWithUpload(t *testing.T) (uuid.UUID, string) {
	t.Helper()
	ctx := context.Background()
	id := uuid.New()
	path := commonservice.JobObjectPath(id, "upload.jpeg")
	// One transaction: the job must not be seen without its ledger row.
	tx, err := testDb.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`INSERT INTO telegram_job (id, source, media_type, status, account_id, chat_id, message_id, user_id, updated_at, locked_by, locked_until)
		VALUES ($1, 'telegram_file', 'image', 'done', $2, 1, 1, 1, now() - interval '30 days', 'other-pod', now() + interval '1 hour')`, id, uuid.New()); err != nil {
		t.Fatalf("insert job: %v", err)
	}
	if _, err := tx.Exec(`INSERT INTO job_object (path, job_id, state) VALUES ($1, $2, 'reserved')`, path, id); err != nil {
		t.Fatalf("reserve: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := testMinioClient.PutObject(ctx, testTempBucket, path, strings.NewReader("x"), 1, minio.PutObjectOptions{}); err != nil {
		t.Fatalf("put: %v", err)
	}
	return id, path
}

func releaseLease(t *testing.T, id uuid.UUID) {
	t.Helper()
	if _, err := testDb.Exec("UPDATE telegram_job SET locked_by = NULL, locked_until = NULL WHERE id = $1", id); err != nil {
		t.Fatal(err)
	}
}

func jobRowExists(t *testing.T, id uuid.UUID) bool {
	t.Helper()
	var n int
	if err := testDb.QueryRow("SELECT count(*) FROM telegram_job WHERE id = $1", id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n == 1
}

func jobCleaned(t *testing.T, id uuid.UUID) bool {
	t.Helper()
	var cleaned bool
	if err := testDb.QueryRow("SELECT cleaned FROM telegram_job WHERE id = $1", id).Scan(&cleaned); err != nil {
		t.Fatal(err)
	}
	return cleaned
}

func TestPurge_KeepsUncleanedJob(t *testing.T) {
	id, path := finishedJobWithUpload(t)

	if _, err := testJobs.Purge(context.Background(), time.Now()); err != nil {
		t.Fatalf("purge: %v", err)
	}
	if !jobRowExists(t, id) || !objectExists(t, path) {
		t.Fatal("an uncleaned job must not be purged: its ledger rows would go and the object leak")
	}
	releaseLease(t, id)
}

func TestCleanup_DeletesObjectsOfFinishedJob_ThenPurgeRemovesIt(t *testing.T) {
	ctx := context.Background()
	id, path := finishedJobWithUpload(t)
	releaseLease(t, id)

	testEngine.Tick(ctx)
	if left, reserved := jobObjectsLeft(t, id); len(left) != 0 || reserved != 0 || objectExists(t, path) {
		t.Fatalf("objects left = %v, reserved = %d, want none", left, reserved)
	}
	if !jobCleaned(t, id) {
		t.Fatal("a finished job whose objects are deleted must be cleaned")
	}

	// An object reserved later (a late run) makes the job uncleaned again,
	// and the next tick deletes it.
	late := commonservice.JobObjectPath(id, "late.jpeg")
	if err := testObjects.Reserve(ctx, id, late, false); err != nil {
		t.Fatal(err)
	}
	if _, err := testMinioClient.PutObject(ctx, testTempBucket, late, strings.NewReader("x"), 1, minio.PutObjectOptions{}); err != nil {
		t.Fatal(err)
	}
	if jobCleaned(t, id) {
		t.Fatal("a job that reserved a new object must not stay cleaned")
	}
	testEngine.Tick(ctx)
	if left, reserved := jobObjectsLeft(t, id); len(left) != 0 || reserved != 0 || !jobCleaned(t, id) {
		t.Fatalf("after the late object: left = %v, reserved = %d, cleaned = %v; want it deleted and the job cleaned", left, reserved, jobCleaned(t, id))
	}

	if _, err := testJobs.Purge(ctx, time.Now()); err != nil {
		t.Fatalf("purge: %v", err)
	}
	if jobRowExists(t, id) {
		t.Error("a cleaned finished job must be purged")
	}
}
