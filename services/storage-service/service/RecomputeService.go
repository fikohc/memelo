package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/service/job"
	"github.com/fikohc/memelo/storage-service/storage"
	"github.com/google/uuid"
)

var (
	ErrRecomputeJobNotFound = errors.New("recompute job not found")
	ErrNothingToRecompute   = errors.New("no recompute option set")
)

type RecomputeOptions struct {
	ComputeExtractor   bool
	ComputeEmbedding   bool
	UpdateStorageItems bool
	CheckDuplicates    bool

	IncludeManualEdited bool
	ComputeTags         bool
}

type RecomputeState int32

const (
	RecomputeStatePending RecomputeState = iota
	RecomputeStateRunning
	RecomputeStateDone
	RecomputeStateFailed
	// RecomputeStateDuplicate: the meme was a duplicate and was deleted.
	RecomputeStateDuplicate
	// RecomputeStateSkipped: the meme is manually edited and every option
	// writes an edited field.
	RecomputeStateSkipped
)

// RecomputeJobStatus is the status of the recompute of one meme.
type RecomputeJobStatus struct {
	JobId string
	State RecomputeState
	// MemeId is the meme kept: the recomputed one, or for a duplicate the
	// one it duplicated.
	MemeId        *uuid.UUID
	DeletedMemeId *uuid.UUID
	Error         string
}

// RecomputeService recomputes one meme as a persistent recompute_item job.
type RecomputeService interface {
	// Start recomputes the meme if it belongs to one of accountIds; the job
	// runs as the meme's own account.
	Start(ctx context.Context, accountIds []uuid.UUID, memeId uuid.UUID, opts RecomputeOptions) (string, error)
	GetJobStatus(ctx context.Context, jobId string) (*RecomputeJobStatus, error)
}

type RecomputeServiceImpl struct {
	engine   job.Engine
	metadata storage.MetadataStorageService
}

func (r *RecomputeServiceImpl) Start(ctx context.Context, accountIds []uuid.UUID, memeId uuid.UUID, opts RecomputeOptions) (string, error) {
	j, err := NewRecomputeJob(ctx, r.metadata, uuid.New(), accountIds, memeId, opts)
	if err != nil {
		return "", err
	}
	stored, _, err := r.engine.Submit(ctx, job.NewJob{Job: *j})
	if err != nil {
		return "", fmt.Errorf("submit recompute job: %w", err)
	}
	return stored.Id.String(), nil
}

// NewRecomputeJob builds the recompute_item job of a meme of one of the
// accounts; the meme must exist (its type is the job's media type). The job
// runs as the account the meme belongs to.
func NewRecomputeJob(
	ctx context.Context,
	metadata storage.MetadataStorageService,
	jobId uuid.UUID,
	accountIds []uuid.UUID,
	memeId uuid.UUID,
	opts RecomputeOptions,
) (*entity.Job, error) {
	o := entity.RecomputeJobOptions(opts)
	if !o.WritesEditable() && !o.WritesOther() {
		return nil, ErrNothingToRecompute
	}
	doc, err := metadata.GetById(ctx, accountIds, memeId)
	if err != nil {
		return nil, fmt.Errorf("get meme %s: %w", memeId, err)
	}
	if doc == nil {
		return nil, fmt.Errorf("%w: %s", ErrMemeNotFound, memeId)
	}
	return &entity.Job{
		Id:        jobId,
		Type:      entity.JobTypeRecomputeItem,
		MediaType: doc.Type,
		AccountId: doc.AccountId,
		Params: entity.JobParams{Recompute: &entity.RecomputeParams{
			RecomputeJobOptions: o,
			TargetImageId:       &memeId,
		}},
	}, nil
}

func (r *RecomputeServiceImpl) GetJobStatus(ctx context.Context, jobId string) (*RecomputeJobStatus, error) {
	id, err := uuid.Parse(jobId)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrRecomputeJobNotFound, jobId)
	}
	j, err := r.engine.Get(ctx, id)
	if errors.Is(err, job.ErrJobNotFound) || (err == nil && j.Type != entity.JobTypeRecomputeItem) {
		return nil, fmt.Errorf("%w: %s", ErrRecomputeJobNotFound, jobId)
	}
	if err != nil {
		return nil, err
	}
	return &RecomputeJobStatus{
		JobId:         jobId,
		State:         recomputeState(j),
		MemeId:        j.Result.MemeId,
		DeletedMemeId: j.Result.DeletedMemeId,
		Error:         j.Error,
	}, nil
}

func recomputeState(j *entity.Job) RecomputeState {
	switch j.Status {
	case entity.JobStatusNew:
		return RecomputeStatePending
	case entity.JobStatusDone:
		if j.Result.Skipped {
			return RecomputeStateSkipped
		}
		return RecomputeStateDone
	case entity.JobStatusDuplicate:
		return RecomputeStateDuplicate
	case entity.JobStatusFailed:
		return RecomputeStateFailed
	default:
		return RecomputeStateRunning
	}
}

func NewRecomputeService(engine job.Engine, metadata storage.MetadataStorageService) RecomputeService {
	return &RecomputeServiceImpl{engine: engine, metadata: metadata}
}
