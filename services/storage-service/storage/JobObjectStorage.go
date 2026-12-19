package storage

import (
	"context"
	"errors"
	"fmt"

	commonservice "github.com/fikohc/memelo/common/service"
	commonstorage "github.com/fikohc/memelo/common/storage"
	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// ErrObjectOwnedByOtherJob is returned when reserving a path another job owns.
var ErrObjectOwnedByOtherJob = errors.New("object is owned by another job")

const argReserved = "reserved"

// JobObjectStorage is the ledger of the S3 objects jobs own (job_object), in
// the temp and the media bucket. A create job releases its media objects to
// the meme in its DONE write (JobStorage); everything still reserved when a
// job finishes is deleted by the scheduler.
type JobObjectStorage interface {
	// Reserve records that job owns the object before it is written. A path
	// the job reserved before is reserved again; one of another job fails.
	// export marks an object handed to another service (none here so far).
	// A job cleaned already becomes uncleaned, so its cleanup deletes it.
	Reserve(ctx context.Context, jobId uuid.UUID, bucket entity.ObjectBucket, path string, export bool) error
	ListReserved(ctx context.Context, jobId uuid.UUID) ([]entity.JobObject, error)
	MarkObjectDeleted(ctx context.Context, bucket entity.ObjectBucket, path string) error
}

// reserveSql returns 1 if the object is the job's now.
const reserveSql = `
WITH reserved AS (
    INSERT INTO job_object (bucket, path, job_id, state, export) VALUES (@bucket, @path, @job, @reserved, @export)
    ON CONFLICT (bucket, path) DO UPDATE SET state = @reserved, export = EXCLUDED.export
    WHERE job_object.job_id = EXCLUDED.job_id
    RETURNING job_id),
uncleaned AS (
    UPDATE job SET cleaned = false WHERE cleaned AND id IN (SELECT job_id FROM reserved))
SELECT count(*) FROM reserved`

const listReservedSql = `
SELECT * FROM job_object WHERE job_id = @job AND state = @reserved ORDER BY created_at`

const markObjectDeletedSql = `
UPDATE job_object SET state = @deleted WHERE bucket = @bucket AND path = @path AND state = @reserved`

type jobObjectStorage struct {
	db *gorm.DB
}

func NewJobObjectStorage(db *gorm.DB) JobObjectStorage {
	return &jobObjectStorage{db: db}
}

func (s *jobObjectStorage) Reserve(ctx context.Context, jobId uuid.UUID, bucket entity.ObjectBucket, path string, export bool) error {
	var n int
	err := s.db.WithContext(ctx).Raw(reserveSql, map[string]any{
		"bucket": bucket, "path": path, "job": jobId, argReserved: entity.JobObjectReserved, "export": export,
	}).Scan(&n).Error
	if err != nil {
		return fmt.Errorf("job object: reserve failed: job=%s path=%s/%s: %w", jobId, bucket, path, err)
	}
	if n == 0 {
		return fmt.Errorf("job object: reserve failed: job=%s path=%s/%s: %w", jobId, bucket, path, ErrObjectOwnedByOtherJob)
	}
	return nil
}

func (s *jobObjectStorage) ListReserved(ctx context.Context, jobId uuid.UUID) ([]entity.JobObject, error) {
	var objs []entity.JobObject
	err := s.db.WithContext(ctx).Raw(listReservedSql, map[string]any{"job": jobId, argReserved: entity.JobObjectReserved}).Scan(&objs).Error
	if err != nil {
		return nil, fmt.Errorf("job object: list reserved failed: job=%s: %w", jobId, err)
	}
	return objs, nil
}

func (s *jobObjectStorage) MarkObjectDeleted(ctx context.Context, bucket entity.ObjectBucket, path string) error {
	err := s.db.WithContext(ctx).Exec(markObjectDeletedSql, map[string]any{
		"bucket": bucket, "path": path, argReserved: entity.JobObjectReserved, "deleted": entity.JobObjectDeleted,
	}).Error
	if err != nil {
		return fmt.Errorf("job object: mark deleted failed: %s/%s: %w", bucket, path, err)
	}
	return nil
}

// tempLedger is the ledger the shared scoped temp-data service records into:
// job_object rows in the temp bucket.
type tempLedger struct {
	objects JobObjectStorage
}

// NewTempJobObjectLedger adapts JobObjectStorage to the shared ledger of the
// temp bucket.
func NewTempJobObjectLedger(objects JobObjectStorage) commonservice.JobObjectLedger {
	return &tempLedger{objects: objects}
}

func (l *tempLedger) Reserve(ctx context.Context, jobId uuid.UUID, path string, export bool) error {
	return l.objects.Reserve(ctx, jobId, entity.BucketTemp, path, export)
}

// NewScopedTmpDataService is the TmpDataService every storage-service user
// gets, so pipeline steps that close their data are safe inside a job.
func NewScopedTmpDataService(adapter TmpDataServiceS3OperationsAdapter, ledger commonservice.JobObjectLedger) (commonservice.TmpDataService, error) {
	return commonservice.NewScopedTmpDataService(adapter, ledger)
}

// ObjectDeleter deletes job-owned objects during cleanup.
type ObjectDeleter interface {
	Delete(ctx context.Context, bucket entity.ObjectBucket, path string) error
}

type objectDeleter struct {
	temp  commonstorage.S3OperationsAdapter
	media commonstorage.S3OperationsAdapter
}

func NewObjectDeleter(tempOps TmpDataServiceS3OperationsAdapter, mediaOps MediaStorageServiceS3Adapter) ObjectDeleter {
	return &objectDeleter{temp: tempOps, media: mediaOps}
}

func (d *objectDeleter) Delete(ctx context.Context, bucket entity.ObjectBucket, path string) error {
	switch bucket {
	case entity.BucketTemp:
		return d.temp.Delete(ctx, path)
	case entity.BucketMedia:
		return d.media.Delete(ctx, path)
	default:
		return fmt.Errorf("unknown bucket %q", bucket)
	}
}
