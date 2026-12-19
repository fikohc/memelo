package functional_test //nolint

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	ytstorage "github.com/fikohc/memelo/youtube-service/storage"
	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/google/uuid"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestJobObjects_ReserveListMarkDeleted(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	a, b := createJob(t, ownerA, ttl), createJob(t, ownerA, ttl)

	for _, p := range []string{"jobs/a/1.mp4", "jobs/a/2.mp4"} {
		if err := testObjects.Reserve(ctx, a.Id, p, true); err != nil {
			t.Fatalf("reserve %s: %v", p, err)
		}
	}
	// Reserving again (a retried upload) is fine; another job's path is not.
	if err := testObjects.Reserve(ctx, a.Id, "jobs/a/1.mp4", true); err != nil {
		t.Errorf("re-reserve by the same job: %v", err)
	}
	if err := testObjects.Reserve(ctx, b.Id, "jobs/a/1.mp4", true); !errors.Is(err, ytstorage.ErrObjectOwnedByOtherJob) {
		t.Errorf("reserve another job's path: err = %v, want ErrObjectOwnedByOtherJob", err)
	}

	if got, err := testObjects.ListReserved(ctx, a.Id, true); err != nil || !reflect.DeepEqual(got, []string{"jobs/a/1.mp4", "jobs/a/2.mp4"}) {
		t.Fatalf("reserved = %v, %v; want both paths", got, err)
	}
	if err := testObjects.MarkDeleted(ctx, a.Id, "jobs/a/1.mp4"); err != nil {
		t.Fatalf("mark deleted: %v", err)
	}
	// Another job can't mark a's object.
	if err := testObjects.MarkDeleted(ctx, b.Id, "jobs/a/2.mp4"); err != nil {
		t.Fatalf("mark deleted by other job: %v", err)
	}
	if got, _ := testObjects.ListReserved(ctx, a.Id, true); !reflect.DeepEqual(got, []string{"jobs/a/2.mp4"}) {
		t.Errorf("reserved = %v, want only the undeleted path", got)
	}
}

func TestJobObjects_DeletedWithJob(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	job := createJob(t, ownerA, ttl)
	if err := testObjects.Reserve(ctx, job.Id, "jobs/x/1.mp4", true); err != nil {
		t.Fatal(err)
	}
	if err := testDb.Exec("DELETE FROM download_job WHERE id = ?", job.Id).Error; err != nil {
		t.Fatal(err)
	}
	var n int64
	testDb.Raw("SELECT count(*) FROM job_object").Scan(&n)
	if n != 0 {
		t.Errorf("job_object rows = %d after the job was deleted, want 0", n)
	}
}

// TestMigration_S3IdsMovedToJobObject runs migration 0004 on jobs written
// with the s3_ids column: the download's path moves to s3_path, the downloads
// become export objects, reserved for an uncleaned job, deleted for a cleaned
// one, whose 'cleaned' status becomes the flag; down puts them back.
func TestMigration_S3IdsMovedToJobObject(t *testing.T) {
	db, m := migrationDb(t, "youtube_migrate")
	if err := m.Migrate(3); err != nil {
		t.Fatalf("migrate to 3: %v", err)
	}
	open, cleaned := uuid.New(), uuid.New()
	insert := `INSERT INTO download_job (id, url, status, ttl_seconds, s3_ids) VALUES (?, 'https://youtu.be/x', ?, 60, ?::jsonb)`
	if err := db.Exec(insert, open, "completed", `["a.mp4","b.mp4"]`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(insert, cleaned, "cleaned", `["c.mp4"]`).Error; err != nil {
		t.Fatal(err)
	}

	if err := m.Migrate(4); err != nil {
		t.Fatalf("migrate to 4: %v", err)
	}
	var s3Path string
	if err := db.Raw("SELECT s3_path FROM download_job WHERE id = ?", open).Scan(&s3Path).Error; err != nil || s3Path != "a.mp4" {
		t.Fatalf("s3_path = %q, %v; want the first download", s3Path, err)
	}
	type row struct {
		Path   string
		JobId  uuid.UUID
		State  string
		Export bool
	}
	var rows []row
	if err := db.Raw("SELECT path, job_id, state, export FROM job_object ORDER BY path").Scan(&rows).Error; err != nil {
		t.Fatal(err)
	}
	want := []row{{"a.mp4", open, "reserved", true}, {"b.mp4", open, "reserved", true}, {"c.mp4", cleaned, "deleted", true}}
	if !reflect.DeepEqual(rows, want) {
		t.Fatalf("job_object = %+v, want %+v", rows, want)
	}

	type job struct {
		Status    string
		Cleaned   bool
		HasFinish bool
	}
	var jobs []job
	if err := db.Raw("SELECT status, cleaned, finished_at IS NOT NULL AS has_finish FROM download_job WHERE id IN (?, ?) ORDER BY cleaned", open, cleaned).Scan(&jobs).Error; err != nil {
		t.Fatal(err)
	}
	if want := []job{{"completed", false, true}, {"completed", true, true}}; !reflect.DeepEqual(jobs, want) {
		t.Fatalf("jobs after up = %+v, want %+v", jobs, want)
	}

	if err := m.Migrate(3); err != nil {
		t.Fatalf("migrate down to 3: %v", err)
	}
	var status string
	if err := db.Raw("SELECT status FROM download_job WHERE id = ?", cleaned).Scan(&status).Error; err != nil || status != "cleaned" {
		t.Errorf("status of the cleaned job after down = %q, %v; want cleaned", status, err)
	}
	var s3Ids string
	if err := db.Raw("SELECT s3_ids::text FROM download_job WHERE id = ?", open).Scan(&s3Ids).Error; err != nil {
		t.Fatal(err)
	}
	if s3Ids != `["a.mp4", "b.mp4"]` {
		t.Errorf("s3_ids after down = %s, want both paths back", s3Ids)
	}
}

// migrationDb creates an empty database next to the test one and a migrator
// over the migration files.
func migrationDb(t *testing.T, name string) (*gorm.DB, *migrate.Migrate) {
	t.Helper()
	if err := testDb.Exec("DROP DATABASE IF EXISTS " + name).Error; err != nil {
		t.Fatal(err)
	}
	if err := testDb.Exec("CREATE DATABASE " + name).Error; err != nil {
		t.Fatal(err)
	}
	dsn := strings.Replace(testDsn, "/"+testDbName+"?", "/"+name+"?", 1)
	src, err := iofs.New(os.DirFS("../../storage/migrations"), ".")
	if err != nil {
		t.Fatal(err)
	}
	m, err := migrate.NewWithSourceInstance("iofs", src, dsn)
	if err != nil {
		t.Fatal(err)
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = m.Close()
		if sqlDb, err := db.DB(); err == nil {
			_ = sqlDb.Close()
		}
	})
	return db, m
}
