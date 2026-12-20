package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/fikohc/memelo/telegram-service/entity"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var ErrJobNotFound = errors.New("job not found")

// JobWrite is one fenced state write: it applies only while Owner holds the
// job's lease at the job's version, and increments the version.
type JobWrite struct {
	Job   *entity.Job
	Owner string
	// Release frees the lease in the same write.
	Release bool
	// NewRequest stores the job's RequestId and RequestKind as unsent with no
	// response, and makes the job wait for it. The caller releases the lease
	// in the same write and sends the request only after it committed, so the
	// response always finds the job waiting.
	NewRequest bool
	// ClearRequest drops the request and response of the status the job
	// leaves.
	ClearRequest bool
}

// JobStorage stores jobs. A lease is free when locked_until is NULL or in the
// past; taking a lease increments the job's version, so a write of an
// earlier holder (even of the same pod) fails.
type JobStorage interface {
	// Create stores a new job, idempotent by id: for an existing id the
	// stored job is returned and created is false.
	Create(ctx context.Context, job *entity.Job) (stored *entity.Job, created bool, err error)
	Get(ctx context.Context, id uuid.UUID) (*entity.Job, error)
	// TryLease leases an unfinished job that is not waiting; nil if another
	// owner leases it, or it is waiting or finished.
	TryLease(ctx context.Context, id uuid.UUID, owner string, lease time.Duration) (*entity.Job, error)
	// ClaimRunnable leases unfinished jobs that are due and not waiting.
	ClaimRunnable(ctx context.Context, owner string, lease time.Duration, limit int) ([]entity.Job, error)
	// ClaimOverdue leases unfinished jobs past their deadline, waiting or not.
	ClaimOverdue(ctx context.Context, owner string, lease time.Duration, limit int) ([]entity.Job, error)
	ExtendLease(ctx context.Context, id uuid.UUID, owner string, lease time.Duration) (bool, error)
	// Write applies w; false means the lease was lost and nothing was written.
	Write(ctx context.Context, w JobWrite) (bool, error)
	// ReleaseOwned frees all leases of owner (shutdown).
	ReleaseOwned(ctx context.Context, owner string) error

	// Receive stores the response of a request and wakes its job. ok is
	// false for an unknown request or one answered already.
	Receive(ctx context.Context, requestId uuid.UUID, resp *entity.JobResponse) (jobId uuid.UUID, ok bool, err error)
	// MarkSent records that a request was sent.
	MarkSent(ctx context.Context, requestId uuid.UUID) error
	// ClaimResends returns waiting jobs whose request was not sent before
	// unsentBefore, or was sent before staleBefore, and marks them sent, so
	// only one pod re-sends each.
	ClaimResends(ctx context.Context, unsentBefore, staleBefore time.Time, limit int) ([]entity.Job, error)
	// ClaimUncleaned leases up to limit finished, uncleaned jobs with a free
	// lease, whose objects are to be deleted.
	ClaimUncleaned(ctx context.Context, owner string, lease time.Duration, limit int) ([]uuid.UUID, error)
	// FinishCleanup releases the cleanup lease and marks the job cleaned if
	// it owns no reserved objects anymore; false means owner no longer holds it.
	FinishCleanup(ctx context.Context, id uuid.UUID, owner string) (bool, error)
	// Purge deletes cleaned jobs finished before before.
	Purge(ctx context.Context, before time.Time) (int64, error)
	// SetProgressMessage records the job's progress message once it was
	// sent. It is not a state write (no lease, no version): it only fills an
	// empty progress_message_id, and state writes keep it.
	SetProgressMessage(ctx context.Context, id uuid.UUID, messageId int) error
}

type JobStorageImpl struct {
	db *gorm.DB
}

func NewJobStorage(db *gorm.DB) JobStorage {
	return &JobStorageImpl{db: db}
}

const (
	argId       = "id"
	argOwner    = "owner"
	argLease    = "lease"
	argLimit    = "limit"
	argTerminal = "terminal"
)

// tryLeaseSql also takes a lease this pod holds: the scheduler may have
// claimed the job for this pod while a kick had reserved its worker, and then
// the claim's run is dropped. The kick reserved the job first, so nothing else
// on this pod runs it.
const tryLeaseSql = `
UPDATE telegram_job SET locked_by = @owner, locked_until = now() + @lease * interval '1 second', version = version + 1
WHERE id = @id AND status NOT IN @terminal AND NOT waiting AND (locked_until IS NULL OR locked_until < now() OR locked_by = @owner)
RETURNING *`

const claimRunnableSql = `
UPDATE telegram_job SET locked_by = @owner, locked_until = now() + @lease * interval '1 second', version = version + 1
WHERE id IN (
    SELECT id FROM telegram_job
    WHERE status NOT IN @terminal AND NOT waiting AND run_after <= now() AND (locked_until IS NULL OR locked_until < now())
    ORDER BY run_after
    LIMIT @limit
    FOR UPDATE SKIP LOCKED)
RETURNING *`

const claimOverdueSql = `
UPDATE telegram_job SET locked_by = @owner, locked_until = now() + @lease * interval '1 second', version = version + 1
WHERE id IN (
    SELECT id FROM telegram_job
    WHERE status NOT IN @terminal AND deadline < now() AND (locked_until IS NULL OR locked_until < now())
    ORDER BY deadline
    LIMIT @limit
    FOR UPDATE SKIP LOCKED)
RETURNING *`

const extendLeaseSql = `
UPDATE telegram_job SET locked_until = now() + @lease * interval '1 second'
WHERE id = @id AND locked_by = @owner`

const writeJobSql = `
UPDATE telegram_job
SET status = @status, progress_message_id = GREATEST(progress_message_id, @progressMessageId), progress_text = @progressText,
    input_s3_path = @inputS3Path, meme_id = @memeId, duplicate = @duplicate,
    error = @error, attempts = @attempts, run_after = @runAfter,
    request_id = CASE WHEN @newRequest THEN CAST(@requestId AS uuid) WHEN @clearRequest THEN NULL ELSE request_id END,
    request_kind = CASE WHEN @newRequest THEN @requestKind WHEN @clearRequest THEN '' ELSE request_kind END,
    request_sent_at = CASE WHEN @newRequest OR @clearRequest THEN NULL ELSE request_sent_at END,
    response = CASE WHEN @newRequest OR @clearRequest THEN NULL ELSE response END,
    waiting = @newRequest,
    version = version + 1, updated_at = now(),
    locked_by = CASE WHEN @release THEN NULL ELSE locked_by END,
    locked_until = CASE WHEN @release THEN NULL ELSE locked_until END
WHERE id = @id AND locked_by = @owner AND version = @version`

const releaseOwnedSql = `UPDATE telegram_job SET locked_by = NULL, locked_until = NULL WHERE locked_by = @owner`

const receiveSql = `
UPDATE telegram_job SET response = CAST(@response AS jsonb), waiting = false, updated_at = now()
WHERE request_id = @id AND response IS NULL AND status NOT IN @terminal
RETURNING id`

const markSentSql = `UPDATE telegram_job SET request_sent_at = now() WHERE request_id = @id AND request_sent_at IS NULL`

const claimResendsSql = `
UPDATE telegram_job SET request_sent_at = now()
WHERE id IN (
    SELECT id FROM telegram_job
    WHERE waiting AND response IS NULL AND request_id IS NOT NULL AND status NOT IN @terminal
      AND ((request_sent_at IS NULL AND updated_at < @unsentBefore) OR request_sent_at < @staleBefore)
    ORDER BY updated_at
    LIMIT @limit
    FOR UPDATE SKIP LOCKED)
RETURNING *`

// Only cleaned jobs: the cascade would drop the ledger rows of objects that
// are not deleted yet and leak them.
const setProgressMessageSql = `UPDATE telegram_job SET progress_message_id = @messageId WHERE id = @id AND progress_message_id = 0`

const purgeSql = `DELETE FROM telegram_job WHERE status IN @terminal AND cleaned AND updated_at < @before`

const claimUncleanedSql = `
UPDATE telegram_job SET locked_by = @owner, locked_until = now() + @lease * interval '1 second', version = version + 1
WHERE id IN (
    SELECT id FROM telegram_job
    WHERE status IN @terminal AND NOT cleaned AND (locked_until IS NULL OR locked_until < now())
    ORDER BY updated_at
    LIMIT @limit
    FOR UPDATE SKIP LOCKED)
RETURNING id`

const finishCleanupSql = `
UPDATE telegram_job
SET cleaned = NOT EXISTS (SELECT 1 FROM job_object o WHERE o.job_id = telegram_job.id AND o.state = 'reserved'),
    locked_by = NULL, locked_until = NULL
WHERE id = @id AND locked_by = @owner`

func (s *JobStorageImpl) Create(ctx context.Context, job *entity.Job) (*entity.Job, bool, error) {
	res := s.db.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(job)
	if res.Error != nil {
		return nil, false, fmt.Errorf("job: create failed: id=%s: %w", job.Id, res.Error)
	}
	if res.RowsAffected > 0 {
		return job, true, nil
	}
	existing, err := s.Get(ctx, job.Id)
	if err != nil {
		return nil, false, err
	}
	return existing, false, nil
}

func (s *JobStorageImpl) Get(ctx context.Context, id uuid.UUID) (*entity.Job, error) {
	var job entity.Job
	err := s.db.WithContext(ctx).First(&job, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrJobNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("job: get failed: id=%s: %w", id, err)
	}
	return &job, nil
}

func (s *JobStorageImpl) TryLease(ctx context.Context, id uuid.UUID, owner string, lease time.Duration) (*entity.Job, error) {
	jobs, err := s.claim(ctx, "try lease", tryLeaseSql, map[string]any{argId: id, argOwner: owner, argLease: lease.Seconds()})
	if err != nil || len(jobs) == 0 {
		return nil, err
	}
	return &jobs[0], nil
}

func (s *JobStorageImpl) ClaimRunnable(ctx context.Context, owner string, lease time.Duration, limit int) ([]entity.Job, error) {
	return s.claim(ctx, "claim runnable", claimRunnableSql, map[string]any{argOwner: owner, argLease: lease.Seconds(), argLimit: limit})
}

func (s *JobStorageImpl) ClaimOverdue(ctx context.Context, owner string, lease time.Duration, limit int) ([]entity.Job, error) {
	return s.claim(ctx, "claim overdue", claimOverdueSql, map[string]any{argOwner: owner, argLease: lease.Seconds(), argLimit: limit})
}

func (s *JobStorageImpl) claim(ctx context.Context, op string, sql string, args map[string]any) ([]entity.Job, error) {
	args[argTerminal] = entity.TerminalStatuses
	var jobs []entity.Job
	if err := s.db.WithContext(ctx).Raw(sql, args).Scan(&jobs).Error; err != nil {
		return nil, fmt.Errorf("job: %s failed: %w", op, err)
	}
	return jobs, nil
}

func (s *JobStorageImpl) ExtendLease(ctx context.Context, id uuid.UUID, owner string, lease time.Duration) (bool, error) {
	return s.exec(ctx, "extend lease", extendLeaseSql, map[string]any{argId: id, argOwner: owner, argLease: lease.Seconds()})
}

func (s *JobStorageImpl) Write(ctx context.Context, w JobWrite) (bool, error) {
	j := w.Job
	ok, err := s.exec(ctx, "write", writeJobSql, map[string]any{
		argId:               j.Id,
		argOwner:            w.Owner,
		"version":           j.Version,
		"status":            j.Status,
		"progressMessageId": j.ProgressMessageId,
		"progressText":      j.ProgressText,
		"inputS3Path":       j.InputS3Path,
		"memeId":            j.MemeId,
		"duplicate":         j.Duplicate,
		"error":             j.Error,
		"attempts":          j.Attempts,
		"runAfter":          j.RunAfter,
		"requestId":         j.RequestId,
		"requestKind":       j.RequestKind,
		"newRequest":        w.NewRequest,
		"clearRequest":      w.ClearRequest,
		"release":           w.Release,
	})
	if err != nil || !ok {
		return false, err
	}
	j.Version++
	j.Waiting = w.NewRequest
	switch {
	case w.NewRequest:
		j.RequestSentAt, j.Response = nil, nil
	case w.ClearRequest:
		j.RequestId, j.RequestKind, j.RequestSentAt, j.Response = nil, "", nil, nil
	}
	if w.Release {
		j.LockedBy, j.LockedUntil = nil, nil
	}
	return true, nil
}

func (s *JobStorageImpl) ReleaseOwned(ctx context.Context, owner string) error {
	_, err := s.exec(ctx, "release owned", releaseOwnedSql, map[string]any{argOwner: owner})
	return err
}

func (s *JobStorageImpl) Receive(ctx context.Context, requestId uuid.UUID, resp *entity.JobResponse) (uuid.UUID, bool, error) {
	body, err := json.Marshal(resp)
	if err != nil {
		return uuid.Nil, false, fmt.Errorf("job: marshal response failed: request=%s: %w", requestId, err)
	}
	var ids []uuid.UUID
	err = s.db.WithContext(ctx).Raw(receiveSql, map[string]any{
		argId: requestId, "response": string(body), argTerminal: entity.TerminalStatuses,
	}).Scan(&ids).Error
	if err != nil {
		return uuid.Nil, false, fmt.Errorf("job: receive failed: request=%s: %w", requestId, err)
	}
	if len(ids) == 0 {
		return uuid.Nil, false, nil
	}
	return ids[0], true, nil
}

func (s *JobStorageImpl) MarkSent(ctx context.Context, requestId uuid.UUID) error {
	_, err := s.exec(ctx, "mark sent", markSentSql, map[string]any{argId: requestId})
	return err
}

func (s *JobStorageImpl) ClaimResends(ctx context.Context, unsentBefore, staleBefore time.Time, limit int) ([]entity.Job, error) {
	var jobs []entity.Job
	err := s.db.WithContext(ctx).Raw(claimResendsSql, map[string]any{
		"unsentBefore": unsentBefore, "staleBefore": staleBefore, argLimit: limit, argTerminal: entity.TerminalStatuses,
	}).Scan(&jobs).Error
	if err != nil {
		return nil, fmt.Errorf("job: claim resends failed: %w", err)
	}
	return jobs, nil
}

func (s *JobStorageImpl) ClaimUncleaned(ctx context.Context, owner string, lease time.Duration, limit int) ([]uuid.UUID, error) {
	var ids []uuid.UUID
	err := s.db.WithContext(ctx).Raw(claimUncleanedSql, map[string]any{
		argOwner: owner, argLease: lease.Seconds(), argLimit: limit, argTerminal: entity.TerminalStatuses,
	}).Scan(&ids).Error
	if err != nil {
		return nil, fmt.Errorf("job: claim uncleaned failed: %w", err)
	}
	return ids, nil
}

func (s *JobStorageImpl) FinishCleanup(ctx context.Context, id uuid.UUID, owner string) (bool, error) {
	return s.exec(ctx, "finish cleanup", finishCleanupSql, map[string]any{argId: id, argOwner: owner})
}

func (s *JobStorageImpl) SetProgressMessage(ctx context.Context, id uuid.UUID, messageId int) error {
	_, err := s.exec(ctx, "set progress message", setProgressMessageSql, map[string]any{argId: id, "messageId": messageId})
	return err
}

func (s *JobStorageImpl) Purge(ctx context.Context, before time.Time) (int64, error) {
	res := s.db.WithContext(ctx).Exec(purgeSql, map[string]any{argTerminal: entity.TerminalStatuses, "before": before})
	if res.Error != nil {
		return 0, fmt.Errorf("job: purge failed: %w", res.Error)
	}
	return res.RowsAffected, nil
}

func (s *JobStorageImpl) exec(ctx context.Context, op string, sql string, args map[string]any) (bool, error) {
	res := s.db.WithContext(ctx).Exec(sql, args)
	if res.Error != nil {
		return false, fmt.Errorf("job: %s failed: %w", op, res.Error)
	}
	return res.RowsAffected > 0, nil
}
