package storage

import (
	"context"
	"errors"
	"fmt"

	commonservice "github.com/fikohc/memelo/common/service"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// ErrObjectOwnedByOtherJob is returned when reserving a path another job owns.
var ErrObjectOwnedByOtherJob = errors.New("object is owned by another job")

const (
	jobObjectReserved = "reserved"
	jobObjectDeleted  = "deleted"

	argJob      = "job"
	argReserved = "reserved"
)

// JobObjectStorage is the ledger of the temp objects jobs own (job_object).
type JobObjectStorage interface {
	commonservice.JobObjectLedger
	commonservice.JobObjectStore
}

// reserveSql returns 1 if the path is the job's now. A job cleaned already
// becomes uncleaned, so its cleanup deletes the late object.
const reserveSql = `
WITH reserved AS (
    INSERT INTO job_object (path, job_id, state, export) VALUES (@path, @job, @reserved, @export)
    ON CONFLICT (path) DO UPDATE SET state = @reserved, export = EXCLUDED.export
    WHERE job_object.job_id = EXCLUDED.job_id
    RETURNING job_id),
uncleaned AS (
    UPDATE telegram_job SET cleaned = false WHERE cleaned AND id IN (SELECT job_id FROM reserved))
SELECT count(*) FROM reserved`

const listReservedSql = `
SELECT path FROM job_object
WHERE job_id = @job AND state = @reserved AND (@withExport OR NOT export)
ORDER BY created_at, path`

const markDeletedSql = `
UPDATE job_object SET state = @deleted WHERE job_id = @job AND path = @path AND state = @reserved`

type jobObjectStorage struct {
	db *gorm.DB
}

func NewJobObjectStorage(db *gorm.DB) JobObjectStorage {
	return &jobObjectStorage{db: db}
}

func (s *jobObjectStorage) Reserve(ctx context.Context, jobId uuid.UUID, path string, export bool) error {
	var n int
	err := s.db.WithContext(ctx).Raw(reserveSql, map[string]any{
		"path": path, argJob: jobId, argReserved: jobObjectReserved, "export": export,
	}).Scan(&n).Error
	if err != nil {
		return fmt.Errorf("job object: reserve failed: job=%s path=%s: %w", jobId, path, err)
	}
	if n == 0 {
		return fmt.Errorf("job object: reserve failed: job=%s path=%s: %w", jobId, path, ErrObjectOwnedByOtherJob)
	}
	return nil
}

func (s *jobObjectStorage) ListReserved(ctx context.Context, jobId uuid.UUID, withExport bool) ([]string, error) {
	var paths []string
	err := s.db.WithContext(ctx).Raw(listReservedSql, map[string]any{
		argJob: jobId, argReserved: jobObjectReserved, "withExport": withExport,
	}).Scan(&paths).Error
	if err != nil {
		return nil, fmt.Errorf("job object: list reserved failed: job=%s: %w", jobId, err)
	}
	return paths, nil
}

func (s *jobObjectStorage) MarkDeleted(ctx context.Context, jobId uuid.UUID, path string) error {
	err := s.db.WithContext(ctx).Exec(markDeletedSql, map[string]any{
		argJob: jobId, "path": path, argReserved: jobObjectReserved, "deleted": jobObjectDeleted,
	}).Error
	if err != nil {
		return fmt.Errorf("job object: mark deleted failed: job=%s path=%s: %w", jobId, path, err)
	}
	return nil
}
