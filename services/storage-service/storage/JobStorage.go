package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var (
	ErrJobNotFound = errors.New("job not found")
	// ErrInvalidJobParams is returned when a job's params don't match its type.
	ErrInvalidJobParams = errors.New("invalid job params")
	// ErrObjectOwnedByOtherJob is returned when reserving a path another job owns.
	ErrObjectOwnedByOtherJob = errors.New("object is owned by another job")
)

// JobWrite is one fenced state write: it applies only while owner holds the
// job's lease at the given version, and increments the version.
type JobWrite struct {
	Job   *entity.Job
	Owner string
	// Release frees the lease in the same write.
	Release bool
	// NewRequests are inserted as pending; existing ids are kept as they are.
	NewRequests []entity.JobRequest
	// RequestStates moves requests of the job to a new state.
	RequestStates map[uuid.UUID]entity.JobRequestState
	// Children are inserted with their params; existing ids are kept as they are.
	Children []entity.Job
	// ReleaseMedia hands the job's reserved media-bucket objects over (DONE).
	ReleaseMedia bool
	// WakeParent wakes the job's parent (a child finished).
	WakeParent bool
}

// ChildCounts summarizes the children of a recompute batch.
type ChildCounts struct {
	Total    int
	Finished int
	Failed   int
}

// JobStorage stores jobs, their requests and their owned objects. A lease is
// free when locked_until is NULL or in the past. Taking a lease increments the
// job's version, so a write of an earlier holder (even of the same pod) fails.
type JobStorage interface {
	// Create inserts job unless a job with its id exists; then nothing is
	// changed and the existing job is returned with created == false.
	Create(ctx context.Context, job *entity.Job) (stored *entity.Job, created bool, err error)
	Get(ctx context.Context, id uuid.UUID) (*entity.Job, error)

	// TryLease leases an unfinished job whose lease is free; nil when it isn't.
	TryLease(ctx context.Context, id uuid.UUID, owner string, lease time.Duration) (*entity.Job, error)
	// GetOwned returns the job while owner still holds its lease; nil otherwise.
	GetOwned(ctx context.Context, id uuid.UUID, owner string) (*entity.Job, error)
	// ClaimRunnable leases up to limit unfinished, non-waiting jobs whose
	// lease is free and whose RunAfter passed.
	ClaimRunnable(ctx context.Context, owner string, lease time.Duration, limit int) ([]entity.Job, error)
	// ClaimOverdue leases up to limit unfinished jobs past their deadline.
	ClaimOverdue(ctx context.Context, owner string, lease time.Duration, limit int) ([]entity.Job, error)
	ExtendLease(ctx context.Context, id uuid.UUID, owner string, lease time.Duration) (bool, error)
	// Write applies w; false means owner lost the lease and nothing was changed.
	Write(ctx context.Context, w JobWrite) (bool, error)
	// Release frees owner's lease. With waiting, the job waits for a wake-up,
	// and the release fails (false) if a wake-up happened since wakeSeq was
	// read: the caller has new work and still holds the lease.
	Release(ctx context.Context, id uuid.UUID, owner string, version int64, waiting bool, wakeSeq int64) (bool, error)
	// ReleaseOwned frees all leases of owner, at shutdown.
	ReleaseOwned(ctx context.Context, owner string) error
	// Wake makes a waiting job runnable without starting it; Receive and
	// Write wake jobs in their own transactions. Used by tests to race a
	// wake-up against a release.
	Wake(ctx context.Context, id uuid.UUID) error

	ListRequests(ctx context.Context, jobId uuid.UUID) ([]entity.JobRequest, error)
	// MarkSent records a send of pending or sent requests.
	MarkSent(ctx context.Context, ids []uuid.UUID, deadline time.Time) error
	// Receive stores the response of a pending or sent request and wakes its
	// job. ok is false for an unknown request or one answered before.
	Receive(ctx context.Context, requestId uuid.UUID, resp *entity.FfmpegResponse) (jobId uuid.UUID, ok bool, err error)
	// ClaimResends returns up to limit requests to send again: pending ones
	// older than pendingBefore and sent ones past their deadline. Their
	// deadline is moved to nextDeadline, so other pods skip them meanwhile.
	ClaimResends(ctx context.Context, pendingBefore, nextDeadline time.Time, limit int) ([]entity.JobRequest, error)

	CountChildren(ctx context.Context, parentId uuid.UUID) (ChildCounts, error)
	ListChildren(ctx context.Context, parentId uuid.UUID) ([]entity.Job, error)

	// Reserve records that job owns the object before it is written. A path
	// the job reserved before is reserved again; one of another job fails.
	Reserve(ctx context.Context, jobId uuid.UUID, bucket entity.ObjectBucket, path string) error
	ListReserved(ctx context.Context, jobId uuid.UUID) ([]entity.JobObject, error)
	MarkObjectDeleted(ctx context.Context, bucket entity.ObjectBucket, path string) error
	// ClaimUncleaned leases up to limit finished jobs whose objects were not cleaned yet.
	ClaimUncleaned(ctx context.Context, owner string, lease time.Duration, limit int) ([]entity.Job, error)
	// MarkCleaned records the job's objects as cleaned and releases owner's lease.
	MarkCleaned(ctx context.Context, id uuid.UUID, owner string) (bool, error)
	// Purge deletes cleaned finished jobs last updated before before.
	Purge(ctx context.Context, before time.Time) (int64, error)

	// RequestReply makes a finished job publish its result (again); false
	// means the job is not finished yet and nothing was changed.
	RequestReply(ctx context.Context, id uuid.UUID) (bool, error)
	// ClaimPendingReplies leases up to limit finished jobs, with a free lease,
	// whose result was not published yet.
	ClaimPendingReplies(ctx context.Context, owner string, lease time.Duration, limit int) ([]entity.Job, error)
	// MarkReplySent records a published result and releases owner's lease;
	// false means another pod holds the lease and nothing was changed.
	MarkReplySent(ctx context.Context, id uuid.UUID, owner string) (bool, error)
}

const tryLeaseSql = `
UPDATE job SET locked_by = @owner, locked_until = now() + @lease * interval '1 second', version = version + 1
WHERE id = @id AND status NOT IN @terminal AND (locked_until IS NULL OR locked_until < now())
RETURNING *`

const claimRunnableSql = `
UPDATE job SET locked_by = @owner, locked_until = now() + @lease * interval '1 second', version = version + 1
WHERE id IN (
    SELECT id FROM job
    WHERE status NOT IN @terminal AND NOT waiting AND run_after <= now() AND (locked_until IS NULL OR locked_until < now())
    ORDER BY run_after
    LIMIT @limit
    FOR UPDATE SKIP LOCKED)
RETURNING *`

const claimOverdueSql = `
UPDATE job SET locked_by = @owner, locked_until = now() + @lease * interval '1 second', version = version + 1
WHERE id IN (
    SELECT id FROM job
    WHERE status NOT IN @terminal AND deadline < now() AND (locked_until IS NULL OR locked_until < now())
    ORDER BY deadline
    LIMIT @limit
    FOR UPDATE SKIP LOCKED)
RETURNING *`

const extendLeaseSql = `
UPDATE job SET locked_until = now() + @lease * interval '1 second'
WHERE id = @id AND locked_by = @owner`

const writeJobSql = `
UPDATE job
SET status = @status, context = CAST(@data AS jsonb), result = CAST(@result AS jsonb), error = @error,
    attempts = @attempts, run_after = @runAfter, cleaned = @cleaned, waiting = false,
    version = version + 1, updated_at = now(),
    locked_by = CASE WHEN @release THEN NULL ELSE locked_by END,
    locked_until = CASE WHEN @release THEN NULL ELSE locked_until END
WHERE id = @id AND locked_by = @owner AND version = @version`

const releaseSql = `
UPDATE job SET locked_by = NULL, locked_until = NULL, waiting = @waiting
WHERE id = @id AND locked_by = @owner AND version = @version
  AND (NOT @waiting OR wake_seq = @wakeSeq)`

const releaseOwnedSql = `UPDATE job SET locked_by = NULL, locked_until = NULL WHERE locked_by = @owner`

const wakeSql = `UPDATE job SET waiting = false, wake_seq = wake_seq + 1 WHERE id = @id`

const receiveSql = `
UPDATE job_request SET response = CAST(@response AS jsonb), state = @received, received_at = now()
WHERE id = @id AND state IN (@pending, @sent)
RETURNING job_id`

const markSentSql = `
UPDATE job_request SET state = @sent, sends = sends + 1, sent_at = now(), deadline = @deadline
WHERE id IN @ids AND state IN (@pending, @sent)`

const claimResendsSql = `
UPDATE job_request SET deadline = @nextDeadline
WHERE id IN (
    SELECT id FROM job_request
    WHERE (state = @pending AND created_at < @pendingBefore AND (deadline IS NULL OR deadline < now()))
       OR (state = @sent AND deadline < now())
    ORDER BY created_at
    LIMIT @limit 
    FOR UPDATE SKIP LOCKED)
RETURNING *`

const countChildrenSql = `
SELECT count(*) AS total,
       count(*) FILTER (WHERE status IN @terminal) AS finished,
       count(*) FILTER (WHERE status = @failed) AS failed
FROM job WHERE parent_id = @parent`

const reserveSql = `
INSERT INTO job_object (bucket, path, job_id, state) VALUES (@bucket, @path, @job, @reserved)
ON CONFLICT (bucket, path) DO UPDATE SET state = @reserved
WHERE job_object.job_id = EXCLUDED.job_id`

const claimUncleanedSql = `
UPDATE job SET locked_by = @owner, locked_until = now() + @lease * interval '1 second', version = version + 1
WHERE id IN (
    SELECT id FROM job
    WHERE status IN @terminal AND NOT cleaned AND (locked_until IS NULL OR locked_until < now())
    ORDER BY updated_at
    LIMIT @limit
    FOR UPDATE SKIP LOCKED)
RETURNING *`

const markCleanedSql = `
UPDATE job SET cleaned = true, locked_by = NULL, locked_until = NULL
WHERE id = @id AND locked_by = @owner`

const childRecomputeParamsSql = `
SELECT p.* FROM recompute_params p
JOIN job j ON j.id = p.job_id
WHERE j.parent_id = @parent`

const purgeSql = `DELETE FROM job WHERE status IN @terminal AND cleaned AND updated_at < @before`

const requestReplySql = `
UPDATE job SET reply = true, reply_sent_at = NULL
WHERE id = @id AND status IN @terminal`

const claimPendingRepliesSql = `
UPDATE job SET locked_by = @owner, locked_until = now() + @lease * interval '1 second', version = version + 1
WHERE id IN (
    SELECT id FROM job
    WHERE reply AND reply_sent_at IS NULL AND status IN @terminal AND (locked_until IS NULL OR locked_until < now())
    ORDER BY updated_at
    LIMIT @limit
    FOR UPDATE SKIP LOCKED)
RETURNING *`

const markReplySentSql = `
UPDATE job SET reply_sent_at = now(),
    locked_by = CASE WHEN locked_by = @owner THEN NULL ELSE locked_by END,
    locked_until = CASE WHEN locked_by = @owner THEN NULL ELSE locked_until END
WHERE id = @id AND status IN @terminal
  AND (locked_by IS NULL OR locked_by = @owner OR locked_until < now())`

// Names of the SQL arguments shared by several queries.
const (
	argId       = "id"
	argOwner    = "owner"
	argLease    = "lease"
	argLimit    = "limit"
	argTerminal = "terminal"
	argPending  = "pending"
	argSent     = "sent"
)

type JobStorageImpl struct {
	db *gorm.DB
}

func NewJobStorage(db *gorm.DB) JobStorage {
	return &JobStorageImpl{db: db}
}

func (s *JobStorageImpl) Create(ctx context.Context, job *entity.Job) (*entity.Job, bool, error) {
	if err := checkParams(job); err != nil {
		return nil, false, err
	}
	created := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(job)
		if res.Error != nil || res.RowsAffected == 0 {
			return res.Error
		}
		created = true
		return insertParams(tx, []entity.Job{*job})
	})
	if err != nil {
		return nil, false, fmt.Errorf("job: create failed: id=%s: %w", job.Id, err)
	}
	if created {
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
	jobs := []entity.Job{job}
	if err := s.loadParams(ctx, jobs); err != nil {
		return nil, err
	}
	return &jobs[0], nil
}

func (s *JobStorageImpl) TryLease(ctx context.Context, id uuid.UUID, owner string, lease time.Duration) (*entity.Job, error) {
	jobs, err := s.claim(ctx, "try lease", tryLeaseSql, map[string]any{argId: id, argOwner: owner, argLease: lease.Seconds()})
	if err != nil || len(jobs) == 0 {
		return nil, err
	}
	return &jobs[0], nil
}

func (s *JobStorageImpl) GetOwned(ctx context.Context, id uuid.UUID, owner string) (*entity.Job, error) {
	var jobs []entity.Job
	err := s.db.WithContext(ctx).Where("id = ? AND locked_by = ? AND locked_until > now()", id, owner).Limit(1).Find(&jobs).Error
	if err != nil {
		return nil, fmt.Errorf("job: get owned failed: id=%s: %w", id, err)
	}
	if len(jobs) == 0 {
		return nil, nil
	}
	if err := s.loadParams(ctx, jobs); err != nil {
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

func (s *JobStorageImpl) ClaimUncleaned(ctx context.Context, owner string, lease time.Duration, limit int) ([]entity.Job, error) {
	return s.claim(ctx, "claim uncleaned", claimUncleanedSql, map[string]any{argOwner: owner, argLease: lease.Seconds(), argLimit: limit})
}

func (s *JobStorageImpl) ClaimPendingReplies(ctx context.Context, owner string, lease time.Duration, limit int) ([]entity.Job, error) {
	return s.claim(ctx, "claim pending replies", claimPendingRepliesSql, map[string]any{argOwner: owner, argLease: lease.Seconds(), argLimit: limit})
}

func (s *JobStorageImpl) claim(ctx context.Context, op string, sql string, args map[string]any) ([]entity.Job, error) {
	args[argTerminal] = entity.TerminalStatuses
	var jobs []entity.Job
	if err := s.db.WithContext(ctx).Raw(sql, args).Scan(&jobs).Error; err != nil {
		return nil, fmt.Errorf("job: %s failed: %w", op, err)
	}
	if err := s.loadParams(ctx, jobs); err != nil {
		return nil, err
	}
	return jobs, nil
}

func (s *JobStorageImpl) ExtendLease(ctx context.Context, id uuid.UUID, owner string, lease time.Duration) (bool, error) {
	return s.exec(ctx, s.db, "extend lease", extendLeaseSql, map[string]any{argId: id, argOwner: owner, argLease: lease.Seconds()})
}

func (s *JobStorageImpl) Write(ctx context.Context, w JobWrite) (bool, error) {
	job := w.Job
	data, err := json.Marshal(job.Data)
	if err != nil {
		return false, fmt.Errorf("job: marshal data failed: id=%s: %w", job.Id, err)
	}
	result, err := json.Marshal(job.Result)
	if err != nil {
		return false, fmt.Errorf("job: marshal result failed: id=%s: %w", job.Id, err)
	}

	for i := range w.Children {
		if err := checkParams(&w.Children[i]); err != nil {
			return false, err
		}
	}

	ok := false
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var errWrite error
		ok, errWrite = s.exec(ctx, tx, "write", writeJobSql, map[string]any{
			argId:      job.Id,
			argOwner:   w.Owner,
			"version":  job.Version,
			"status":   job.Status,
			"data":     string(data),
			"result":   string(result),
			"error":    job.Error,
			"attempts": job.Attempts,
			"runAfter": job.RunAfter,
			"cleaned":  job.Cleaned,
			"release":  w.Release,
		})
		if errWrite != nil || !ok {
			// Without the lease nothing else may be written.
			return errWrite
		}
		if len(w.NewRequests) > 0 {
			if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&w.NewRequests).Error; err != nil {
				return fmt.Errorf("insert requests: %w", err)
			}
		}
		for id, state := range w.RequestStates {
			if err := tx.Model(&entity.JobRequest{}).Where("id = ? AND job_id = ?", id, job.Id).Update("state", state).Error; err != nil {
				return fmt.Errorf("update request %s: %w", id, err)
			}
		}
		if len(w.Children) > 0 {
			if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&w.Children).Error; err != nil {
				return fmt.Errorf("insert children: %w", err)
			}
			if err := insertParams(tx, w.Children); err != nil {
				return err
			}
		}
		if w.ReleaseMedia {
			err := tx.Model(&entity.JobObject{}).
				Where("job_id = ? AND bucket = ? AND state = ?", job.Id, entity.BucketMedia, entity.JobObjectReserved).
				Update("state", entity.JobObjectReleased).Error
			if err != nil {
				return fmt.Errorf("release media objects: %w", err)
			}
		}
		if w.WakeParent && job.ParentId != nil {
			if _, err := s.exec(ctx, tx, "wake parent", wakeSql, map[string]any{argId: *job.ParentId}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("job: write failed: id=%s: %w", job.Id, err)
	}
	if ok {
		job.Version++
		job.Waiting = false
		if w.Release {
			job.LockedBy, job.LockedUntil = nil, nil
		}
	}
	return ok, nil
}

func (s *JobStorageImpl) Release(ctx context.Context, id uuid.UUID, owner string, version int64, waiting bool, wakeSeq int64) (bool, error) {
	return s.exec(ctx, s.db, "release", releaseSql, map[string]any{
		argId: id, argOwner: owner, "version": version, "waiting": waiting, "wakeSeq": wakeSeq,
	})
}

func (s *JobStorageImpl) ReleaseOwned(ctx context.Context, owner string) error {
	_, err := s.exec(ctx, s.db, "release owned", releaseOwnedSql, map[string]any{argOwner: owner})
	return err
}

func (s *JobStorageImpl) Wake(ctx context.Context, id uuid.UUID) error {
	_, err := s.exec(ctx, s.db, "wake", wakeSql, map[string]any{argId: id})
	return err
}

func (s *JobStorageImpl) ListRequests(ctx context.Context, jobId uuid.UUID) ([]entity.JobRequest, error) {
	var reqs []entity.JobRequest
	if err := s.db.WithContext(ctx).Where("job_id = ?", jobId).Order("created_at, id").Find(&reqs).Error; err != nil {
		return nil, fmt.Errorf("job: list requests failed: job=%s: %w", jobId, err)
	}
	return reqs, nil
}

func (s *JobStorageImpl) MarkSent(ctx context.Context, ids []uuid.UUID, deadline time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := s.exec(ctx, s.db, "mark sent", markSentSql, map[string]any{
		"ids": ids, "deadline": deadline, argPending: entity.JobRequestPending, argSent: entity.JobRequestSent,
	})
	return err
}

func (s *JobStorageImpl) Receive(ctx context.Context, requestId uuid.UUID, resp *entity.FfmpegResponse) (uuid.UUID, bool, error) {
	body, err := json.Marshal(resp)
	if err != nil {
		return uuid.Nil, false, fmt.Errorf("job: marshal response failed: request=%s: %w", requestId, err)
	}
	var jobIds []uuid.UUID
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		err := tx.Raw(receiveSql, map[string]any{
			argId: requestId, "response": string(body), "received": entity.JobRequestReceived,
			argPending: entity.JobRequestPending, argSent: entity.JobRequestSent,
		}).Scan(&jobIds).Error
		if err != nil || len(jobIds) == 0 {
			return err
		}
		_, err = s.exec(ctx, tx, "wake", wakeSql, map[string]any{argId: jobIds[0]})
		return err
	})
	if err != nil {
		return uuid.Nil, false, fmt.Errorf("job: receive failed: request=%s: %w", requestId, err)
	}
	if len(jobIds) == 0 {
		return uuid.Nil, false, nil
	}
	return jobIds[0], true, nil
}

func (s *JobStorageImpl) ClaimResends(ctx context.Context, pendingBefore, nextDeadline time.Time, limit int) ([]entity.JobRequest, error) {
	var reqs []entity.JobRequest
	err := s.db.WithContext(ctx).Raw(claimResendsSql, map[string]any{
		"pendingBefore": pendingBefore, "nextDeadline": nextDeadline, argLimit: limit,
		argPending: entity.JobRequestPending, argSent: entity.JobRequestSent,
	}).Scan(&reqs).Error
	if err != nil {
		return nil, fmt.Errorf("job: claim resends failed: %w", err)
	}
	return reqs, nil
}

func (s *JobStorageImpl) CountChildren(ctx context.Context, parentId uuid.UUID) (ChildCounts, error) {
	var counts ChildCounts
	err := s.db.WithContext(ctx).Raw(countChildrenSql, map[string]any{
		"parent": parentId, argTerminal: entity.TerminalStatuses, "failed": entity.JobStatusFailed,
	}).Scan(&counts).Error
	if err != nil {
		return ChildCounts{}, fmt.Errorf("job: count children failed: parent=%s: %w", parentId, err)
	}
	return counts, nil
}

func (s *JobStorageImpl) ListChildren(ctx context.Context, parentId uuid.UUID) ([]entity.Job, error) {
	var jobs []entity.Job
	if err := s.db.WithContext(ctx).Where("parent_id = ?", parentId).Order("created_at, id").Find(&jobs).Error; err != nil {
		return nil, fmt.Errorf("job: list children failed: parent=%s: %w", parentId, err)
	}
	// A batch may have more children than a query takes ids, so their
	// params are joined by parent rather than listed by id.
	var params []entity.RecomputeParams
	if err := s.db.WithContext(ctx).Raw(childRecomputeParamsSql, map[string]any{"parent": parentId}).Scan(&params).Error; err != nil {
		return nil, fmt.Errorf("job: list children params failed: parent=%s: %w", parentId, err)
	}
	byId := make(map[uuid.UUID]*entity.RecomputeParams, len(params))
	for i := range params {
		byId[params[i].JobId] = &params[i]
	}
	for i := range jobs {
		jobs[i].Params.Recompute = byId[jobs[i].Id]
	}
	return jobs, nil
}

func (s *JobStorageImpl) Reserve(ctx context.Context, jobId uuid.UUID, bucket entity.ObjectBucket, path string) error {
	if err := reserve(s.db.WithContext(ctx), jobId, bucket, path); err != nil {
		return fmt.Errorf("job: reserve failed: job=%s path=%s/%s: %w", jobId, bucket, path, err)
	}
	return nil
}

func reserve(db *gorm.DB, jobId uuid.UUID, bucket entity.ObjectBucket, path string) error {
	res := db.Exec(reserveSql, map[string]any{"bucket": bucket, "path": path, "job": jobId, "reserved": entity.JobObjectReserved})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrObjectOwnedByOtherJob
	}
	return nil
}

func (s *JobStorageImpl) ListReserved(ctx context.Context, jobId uuid.UUID) ([]entity.JobObject, error) {
	var objs []entity.JobObject
	err := s.db.WithContext(ctx).Where("job_id = ? AND state = ?", jobId, entity.JobObjectReserved).Order("created_at").Find(&objs).Error
	if err != nil {
		return nil, fmt.Errorf("job: list reserved failed: job=%s: %w", jobId, err)
	}
	return objs, nil
}

func (s *JobStorageImpl) MarkObjectDeleted(ctx context.Context, bucket entity.ObjectBucket, path string) error {
	err := s.db.WithContext(ctx).Model(&entity.JobObject{}).
		Where("bucket = ? AND path = ? AND state = ?", bucket, path, entity.JobObjectReserved).
		Update("state", entity.JobObjectDeleted).Error
	if err != nil {
		return fmt.Errorf("job: mark object deleted failed: %s/%s: %w", bucket, path, err)
	}
	return nil
}

func (s *JobStorageImpl) MarkCleaned(ctx context.Context, id uuid.UUID, owner string) (bool, error) {
	return s.exec(ctx, s.db, "mark cleaned", markCleanedSql, map[string]any{argId: id, argOwner: owner})
}

func (s *JobStorageImpl) Purge(ctx context.Context, before time.Time) (int64, error) {
	res := s.db.WithContext(ctx).Exec(purgeSql, map[string]any{argTerminal: entity.TerminalStatuses, "before": before})
	if res.Error != nil {
		return 0, fmt.Errorf("job: purge failed: %w", res.Error)
	}
	return res.RowsAffected, nil
}

func (s *JobStorageImpl) RequestReply(ctx context.Context, id uuid.UUID) (bool, error) {
	return s.exec(ctx, s.db, "request reply", requestReplySql, map[string]any{argId: id, argTerminal: entity.TerminalStatuses})
}

func (s *JobStorageImpl) MarkReplySent(ctx context.Context, id uuid.UUID, owner string) (bool, error) {
	return s.exec(ctx, s.db, "mark reply sent", markReplySentSql, map[string]any{argId: id, argOwner: owner, argTerminal: entity.TerminalStatuses})
}

// exec runs a conditional statement and reports whether it matched a row.
func (s *JobStorageImpl) exec(ctx context.Context, db *gorm.DB, op string, sql string, args map[string]any) (bool, error) {
	res := db.WithContext(ctx).Exec(sql, args)
	if res.Error != nil {
		return false, fmt.Errorf("job: %s failed: %w", op, res.Error)
	}
	return res.RowsAffected > 0, nil
}

// checkParams checks that a job carries exactly the params of its type.
func checkParams(j *entity.Job) error {
	p := j.Params
	var ok bool
	switch j.Type {
	case entity.JobTypeCreateMeme:
		ok = p.CreateMeme != nil && p.UpdateMedia == nil && p.Recompute == nil
	case entity.JobTypeUpdateMedia:
		ok = p.UpdateMedia != nil && p.CreateMeme == nil && p.Recompute == nil
	case entity.JobTypeRecomputeBatch, entity.JobTypeRecomputeItem:
		ok = p.Recompute != nil && p.CreateMeme == nil && p.UpdateMedia == nil
	}
	if !ok {
		return fmt.Errorf("%w: id=%s type=%s", ErrInvalidJobParams, j.Id, j.Type)
	}
	return nil
}

// insertParams inserts the params of jobs into the tables of their types;
// params of existing jobs are kept as they are.
func insertParams(tx *gorm.DB, jobs []entity.Job) error {
	var creates []entity.CreateMemeParams
	var updates []entity.UpdateMediaParams
	var recomputes []entity.RecomputeParams
	for _, j := range jobs {
		switch p := j.Params; {
		case p.CreateMeme != nil:
			c := *p.CreateMeme
			c.JobId = j.Id
			creates = append(creates, c)
		case p.UpdateMedia != nil:
			u := *p.UpdateMedia
			u.JobId = j.Id
			updates = append(updates, u)
		case p.Recompute != nil:
			r := *p.Recompute
			r.JobId = j.Id
			recomputes = append(recomputes, r)
		}
	}
	if err := insertAll(tx, "create_meme", creates); err != nil {
		return err
	}
	if err := insertAll(tx, "update_media", updates); err != nil {
		return err
	}
	return insertAll(tx, "recompute", recomputes)
}

func insertAll[T any](tx *gorm.DB, kind string, rows []T) error {
	if len(rows) == 0 {
		return nil
	}
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&rows).Error; err != nil {
		return fmt.Errorf("insert %s params: %w", kind, err)
	}
	return nil
}

// loadParams sets the params of jobs, one query per job type present. A job
// whose row is missing keeps nil params; its states fail it permanently.
func (s *JobStorageImpl) loadParams(ctx context.Context, jobs []entity.Job) error {
	if len(jobs) == 0 {
		return nil
	}
	byId := make(map[uuid.UUID]*entity.Job, len(jobs))
	var creates, updates, recomputes []uuid.UUID
	for i := range jobs {
		j := &jobs[i]
		byId[j.Id] = j
		switch j.Type {
		case entity.JobTypeCreateMeme:
			creates = append(creates, j.Id)
		case entity.JobTypeUpdateMedia:
			updates = append(updates, j.Id)
		case entity.JobTypeRecomputeBatch, entity.JobTypeRecomputeItem:
			recomputes = append(recomputes, j.Id)
		}
	}
	db := s.db.WithContext(ctx)
	err := loadAll(db, "create_meme", creates, func(p *entity.CreateMemeParams) { byId[p.JobId].Params.CreateMeme = p })
	if err == nil {
		err = loadAll(db, "update_media", updates, func(p *entity.UpdateMediaParams) { byId[p.JobId].Params.UpdateMedia = p })
	}
	if err == nil {
		err = loadAll(db, "recompute", recomputes, func(p *entity.RecomputeParams) { byId[p.JobId].Params.Recompute = p })
	}
	return err
}

func loadAll[T any](db *gorm.DB, kind string, ids []uuid.UUID, set func(*T)) error {
	if len(ids) == 0 {
		return nil
	}
	var rows []T
	if err := db.Where("job_id IN ?", ids).Find(&rows).Error; err != nil {
		return fmt.Errorf("job: load %s params failed: %w", kind, err)
	}
	for i := range rows {
		set(&rows[i])
	}
	return nil
}
