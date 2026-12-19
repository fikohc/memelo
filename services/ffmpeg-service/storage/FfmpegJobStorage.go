package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/fikohc/memelo/ffmpeg-service/entity"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

var ErrJobNotFound = errors.New("ffmpeg job not found")

// FfmpegJobStorage stores ffmpeg jobs and the leases pods hold on them.
// A lease is free when locked_until is NULL or in the past.
type FfmpegJobStorage interface {
	// CreateLeased inserts a new job already leased to owner, so no other pod
	// claims it before owner starts it.
	CreateLeased(ctx context.Context, req entity.JobRequest, ttlSeconds int64, owner string, lease time.Duration) (*entity.FfmpegJob, error)
	Get(ctx context.Context, id uuid.UUID) (*entity.FfmpegJob, error)
	// ClaimCreated leases up to limit unfinished, unexpired jobs with a free
	// lease and counts a new attempt for each of them.
	ClaimCreated(ctx context.Context, owner string, lease time.Duration, limit int) ([]entity.FfmpegJob, error)
	// ClaimExpired leases up to limit jobs past their TTL, not cleaned yet, with a free lease.
	ClaimExpired(ctx context.Context, owner string, lease time.Duration, limit int) ([]entity.FfmpegJob, error)
	// ExtendLease renews the lease of owner; false means owner no longer holds the job.
	ExtendLease(ctx context.Context, id uuid.UUID, owner string, lease time.Duration) (bool, error)
	// Complete, Fail and MarkCleaned set the final status and release the lease;
	// false means owner no longer holds the job and nothing was changed.
	Complete(ctx context.Context, id uuid.UUID, owner string, s3Ids []string, result entity.JobResult) (bool, error)
	Fail(ctx context.Context, id uuid.UUID, owner string, errMsg string) (bool, error)
	MarkCleaned(ctx context.Context, id uuid.UUID, owner string) (bool, error)
	// ReleaseOwned frees all leases of owner, so other pods take its jobs over
	// at once. The interrupted runs of unfinished jobs are not counted as attempts.
	ReleaseOwned(ctx context.Context, owner string) error

	// CreatePendingIdempotent inserts a new unleased job with the given id that
	// publishes its result once finished. If a job with that id exists, nothing
	// is changed and it is returned with created == false.
	CreatePendingIdempotent(ctx context.Context, id uuid.UUID, req entity.JobRequest, ttlSeconds int64) (job *entity.FfmpegJob, created bool, err error)
	// RequestReply makes a finished job publish its result (again); false means
	// the job is not finished yet and nothing was changed.
	RequestReply(ctx context.Context, id uuid.UUID) (bool, error)
	// ClaimPendingReplies leases up to limit finished jobs, with a free lease,
	// whose result was not published yet.
	ClaimPendingReplies(ctx context.Context, owner string, lease time.Duration, limit int) ([]entity.FfmpegJob, error)
	// MarkReplySent records that the result of a finished job was published and
	// releases the lease of owner on it. false means another pod holds the
	// lease or the job is not finished, and nothing was changed.
	MarkReplySent(ctx context.Context, id uuid.UUID, owner string) (bool, error)
}

const createLeasedSql = `
INSERT INTO ffmpeg_job (id, action, input_s3_path, interval_seconds, overlap_seconds, status, ttl_seconds, attempts, locked_by, locked_until)
VALUES (@id, @action, @input, @interval, @overlap, @created, @ttl, 1, @owner, now() + @lease * interval '1 second')
RETURNING *`

const claimCreatedSql = `
UPDATE ffmpeg_job
SET locked_by = @owner, locked_until = now() + @lease * interval '1 second', attempts = attempts + 1
WHERE id IN (
    SELECT id FROM ffmpeg_job
    WHERE status = @created
      AND (locked_until IS NULL OR locked_until < now())
      AND (ttl_seconds < 0 OR start_date + ttl_seconds * interval '1 second' > now())
    ORDER BY start_date
    LIMIT @limit
    FOR UPDATE SKIP LOCKED)
RETURNING *`

const claimExpiredSql = `
UPDATE ffmpeg_job
SET locked_by = @owner, locked_until = now() + @lease * interval '1 second'
WHERE id IN (
    SELECT id FROM ffmpeg_job
    WHERE status <> @cleaned
      AND (locked_until IS NULL OR locked_until < now())
      AND ttl_seconds >= 0
      AND start_date + ttl_seconds * interval '1 second' < now()
    ORDER BY start_date
    LIMIT @limit
    FOR UPDATE SKIP LOCKED)
RETURNING *`

const extendLeaseSql = `
UPDATE ffmpeg_job
SET locked_until = now() + @lease * interval '1 second'
WHERE id = @id AND locked_by = @owner`

const completeSql = `
UPDATE ffmpeg_job
SET status = @completed, s3_ids = CAST(@s3Ids AS jsonb), result = CAST(@result AS jsonb), locked_by = NULL, locked_until = NULL
WHERE id = @id AND locked_by = @owner AND status = @created`

const failSql = `
UPDATE ffmpeg_job
SET status = @failed, error = @error, locked_by = NULL, locked_until = NULL
WHERE id = @id AND locked_by = @owner AND status = @created`

const markCleanedSql = `
UPDATE ffmpeg_job
SET status = @cleaned, locked_by = NULL, locked_until = NULL
WHERE id = @id AND locked_by = @owner`

const releaseOwnedSql = `
UPDATE ffmpeg_job
SET locked_by = NULL, locked_until = NULL,
    attempts = CASE WHEN status = @created AND attempts > 0 THEN attempts - 1 ELSE attempts END
WHERE locked_by = @owner`

const createPendingIdempotentSql = `
INSERT INTO ffmpeg_job (id, action, input_s3_path, interval_seconds, overlap_seconds, status, ttl_seconds, attempts, reply)
VALUES (@id, @action, @input, @interval, @overlap, @created, @ttl, 0, true)
ON CONFLICT (id) DO NOTHING
RETURNING *`

const requestReplySql = `
UPDATE ffmpeg_job
SET reply = true, reply_sent_at = NULL
WHERE id = @id AND status <> @created`

const claimPendingRepliesSql = `
UPDATE ffmpeg_job
SET locked_by = @owner, locked_until = now() + @lease * interval '1 second'
WHERE id IN (
    SELECT id FROM ffmpeg_job
    WHERE reply AND reply_sent_at IS NULL
      AND status <> @created
      AND (locked_until IS NULL OR locked_until < now())
    ORDER BY start_date
    LIMIT @limit
    FOR UPDATE SKIP LOCKED)
RETURNING *`

const markReplySentSql = `
UPDATE ffmpeg_job
SET reply_sent_at = now(), locked_by = NULL, locked_until = NULL
WHERE id = @id AND status <> @created
  AND (locked_by IS NULL OR locked_by = @owner OR locked_until < now())`

// Names of the SQL arguments shared by several queries.
const (
	argOwner   = "owner"
	argLease   = "lease"
	argCreated = "created"
)

type FfmpegJobStorageImpl struct {
	db *gorm.DB
}

func NewFfmpegJobStorage(db *gorm.DB) FfmpegJobStorage {
	return &FfmpegJobStorageImpl{db: db}
}

func (s *FfmpegJobStorageImpl) CreateLeased(ctx context.Context, req entity.JobRequest, ttlSeconds int64, owner string, lease time.Duration) (*entity.FfmpegJob, error) {
	var job entity.FfmpegJob
	err := s.db.WithContext(ctx).Raw(createLeasedSql, map[string]any{
		"id":       uuid.New(),
		"action":   req.Action,
		"input":    req.InputS3Path,
		"interval": req.IntervalSeconds,
		"overlap":  req.OverlapSeconds,
		argCreated: entity.JobStatusCreated,
		"ttl":      ttlSeconds,
		argOwner:   owner,
		argLease:   lease.Seconds(),
	}).Scan(&job).Error
	if err != nil {
		return nil, fmt.Errorf("ffmpeg job: create failed: %w", err)
	}
	return &job, nil
}

func (s *FfmpegJobStorageImpl) Get(ctx context.Context, id uuid.UUID) (*entity.FfmpegJob, error) {
	var job entity.FfmpegJob
	err := s.db.WithContext(ctx).First(&job, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrJobNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("ffmpeg job: get failed: id=%s: %w", id, err)
	}
	return &job, nil
}

func (s *FfmpegJobStorageImpl) ClaimCreated(ctx context.Context, owner string, lease time.Duration, limit int) ([]entity.FfmpegJob, error) {
	var jobs []entity.FfmpegJob
	err := s.db.WithContext(ctx).Raw(claimCreatedSql, map[string]any{
		argOwner:   owner,
		argLease:   lease.Seconds(),
		argCreated: entity.JobStatusCreated,
		"limit":    limit,
	}).Scan(&jobs).Error
	if err != nil {
		return nil, fmt.Errorf("ffmpeg job: claim created failed: %w", err)
	}
	return jobs, nil
}

func (s *FfmpegJobStorageImpl) ClaimExpired(ctx context.Context, owner string, lease time.Duration, limit int) ([]entity.FfmpegJob, error) {
	var jobs []entity.FfmpegJob
	err := s.db.WithContext(ctx).Raw(claimExpiredSql, map[string]any{
		argOwner:  owner,
		argLease:  lease.Seconds(),
		"cleaned": entity.JobStatusCleaned,
		"limit":   limit,
	}).Scan(&jobs).Error
	if err != nil {
		return nil, fmt.Errorf("ffmpeg job: claim expired failed: %w", err)
	}
	return jobs, nil
}

func (s *FfmpegJobStorageImpl) ExtendLease(ctx context.Context, id uuid.UUID, owner string, lease time.Duration) (bool, error) {
	return s.exec(ctx, "extend lease", extendLeaseSql, map[string]any{
		"id":     id,
		argOwner: owner,
		argLease: lease.Seconds(),
	})
}

func (s *FfmpegJobStorageImpl) Complete(ctx context.Context, id uuid.UUID, owner string, s3Ids []string, result entity.JobResult) (bool, error) {
	s3IdsJson, err := json.Marshal(s3Ids)
	if err != nil {
		return false, fmt.Errorf("ffmpeg job: marshal s3 ids failed: id=%s: %w", id, err)
	}
	resultJson, err := json.Marshal(result)
	if err != nil {
		return false, fmt.Errorf("ffmpeg job: marshal result failed: id=%s: %w", id, err)
	}
	return s.exec(ctx, "complete", completeSql, map[string]any{
		"id":        id,
		argOwner:    owner,
		"s3Ids":     string(s3IdsJson),
		"result":    string(resultJson),
		argCreated:  entity.JobStatusCreated,
		"completed": entity.JobStatusCompleted,
	})
}

func (s *FfmpegJobStorageImpl) Fail(ctx context.Context, id uuid.UUID, owner string, errMsg string) (bool, error) {
	return s.exec(ctx, "fail", failSql, map[string]any{
		"id":       id,
		argOwner:   owner,
		"error":    errMsg,
		argCreated: entity.JobStatusCreated,
		"failed":   entity.JobStatusFailed,
	})
}

func (s *FfmpegJobStorageImpl) MarkCleaned(ctx context.Context, id uuid.UUID, owner string) (bool, error) {
	return s.exec(ctx, "mark cleaned", markCleanedSql, map[string]any{
		"id":      id,
		argOwner:  owner,
		"cleaned": entity.JobStatusCleaned,
	})
}

func (s *FfmpegJobStorageImpl) ReleaseOwned(ctx context.Context, owner string) error {
	_, err := s.exec(ctx, "release owned", releaseOwnedSql, map[string]any{
		argOwner:   owner,
		argCreated: entity.JobStatusCreated,
	})
	return err
}

func (s *FfmpegJobStorageImpl) CreatePendingIdempotent(ctx context.Context, id uuid.UUID, req entity.JobRequest, ttlSeconds int64) (*entity.FfmpegJob, bool, error) {
	var job entity.FfmpegJob
	err := s.db.WithContext(ctx).Raw(createPendingIdempotentSql, map[string]any{
		"id":       id,
		"action":   req.Action,
		"input":    req.InputS3Path,
		"interval": req.IntervalSeconds,
		"overlap":  req.OverlapSeconds,
		argCreated: entity.JobStatusCreated,
		"ttl":      ttlSeconds,
	}).Scan(&job).Error
	if err != nil {
		return nil, false, fmt.Errorf("ffmpeg job: create pending failed: id=%s: %w", id, err)
	}
	if job.Id != uuid.Nil {
		return &job, true, nil
	}

	// The insert hit an existing job with this id.
	existing, err := s.Get(ctx, id)
	if err != nil {
		return nil, false, err
	}
	return existing, false, nil
}

func (s *FfmpegJobStorageImpl) RequestReply(ctx context.Context, id uuid.UUID) (bool, error) {
	return s.exec(ctx, "request reply", requestReplySql, map[string]any{
		"id":       id,
		argCreated: entity.JobStatusCreated,
	})
}

func (s *FfmpegJobStorageImpl) ClaimPendingReplies(ctx context.Context, owner string, lease time.Duration, limit int) ([]entity.FfmpegJob, error) {
	var jobs []entity.FfmpegJob
	err := s.db.WithContext(ctx).Raw(claimPendingRepliesSql, map[string]any{
		argOwner:   owner,
		argLease:   lease.Seconds(),
		argCreated: entity.JobStatusCreated,
		"limit":    limit,
	}).Scan(&jobs).Error
	if err != nil {
		return nil, fmt.Errorf("ffmpeg job: claim pending replies failed: %w", err)
	}
	return jobs, nil
}

func (s *FfmpegJobStorageImpl) MarkReplySent(ctx context.Context, id uuid.UUID, owner string) (bool, error) {
	return s.exec(ctx, "mark reply sent", markReplySentSql, map[string]any{
		"id":       id,
		argOwner:   owner,
		argCreated: entity.JobStatusCreated,
	})
}

// exec runs a conditional update and reports whether it matched a row.
func (s *FfmpegJobStorageImpl) exec(ctx context.Context, op string, sql string, args map[string]any) (bool, error) {
	res := s.db.WithContext(ctx).Exec(sql, args)
	if res.Error != nil {
		return false, fmt.Errorf("ffmpeg job: %s failed: %w", op, res.Error)
	}
	return res.RowsAffected > 0, nil
}
