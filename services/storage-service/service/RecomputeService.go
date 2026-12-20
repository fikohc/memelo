package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/service/job"
	storage2 "github.com/fikohc/memelo/storage-service/storage"
	"github.com/google/uuid"
)

var ErrRecomputeJobNotFound = errors.New("recompute job not found")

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
)

type RecomputeJobError struct {
	ObjectId  string
	ErrorText string
}

// RecomputeJobStatus is a recompute batch with its children summed up.
type RecomputeJobStatus struct {
	JobId        string
	State        RecomputeState
	Processed    int32
	Total        int32
	Errors       []RecomputeJobError
	ProcessedIds []string
}

// RecomputeService runs recomputes as persistent jobs: a recompute_batch
// lists the memes of a query and creates one recompute_item per meme.
type RecomputeService interface {
	StartRecompute(ctx context.Context, query map[string]any, params RecomputeOptions) (string, error)
	StartRecomputeById(ctx context.Context, accountId string, id string, params RecomputeOptions) (string, error)
	GetJobStatus(ctx context.Context, jobId string) (*RecomputeJobStatus, error)
}

type RecomputeServiceImpl struct {
	engine job.Engine
	jobs   storage2.JobStorage
}

func (r *RecomputeServiceImpl) StartRecompute(ctx context.Context, query map[string]any, params RecomputeOptions) (string, error) {
	if query == nil {
		query = map[string]any{"match_all": map[string]any{}}
	}
	return r.start(ctx, query, params)
}

func (r *RecomputeServiceImpl) StartRecomputeById(ctx context.Context, accountId string, id string, params RecomputeOptions) (string, error) {
	query := map[string]any{
		"bool": map[string]any{
			"must": map[string]any{
				"ids": map[string]any{
					"values": []string{id},
				},
			},
			"filter": []any{
				map[string]any{
					"term": map[string]any{
						"AccountId": accountId,
					},
				},
			},
		},
	}
	return r.start(ctx, query, params)
}

func (r *RecomputeServiceImpl) start(ctx context.Context, query map[string]any, params RecomputeOptions) (string, error) {
	j, _, err := r.engine.Submit(ctx, job.NewJob{Job: entity.Job{
		Id:   uuid.New(),
		Type: entity.JobTypeRecomputeBatch,
		Params: entity.JobParams{Recompute: &entity.RecomputeParams{
			RecomputeJobOptions: entity.RecomputeJobOptions(params),
			Query:               query,
		}},
	}})
	if err != nil {
		return "", fmt.Errorf("submit recompute job: %w", err)
	}
	return j.Id.String(), nil
}

func (r *RecomputeServiceImpl) GetJobStatus(ctx context.Context, jobId string) (*RecomputeJobStatus, error) {
	id, err := uuid.Parse(jobId)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrRecomputeJobNotFound, jobId)
	}
	batch, err := r.engine.Get(ctx, id)
	if errors.Is(err, job.ErrJobNotFound) || (err == nil && batch.Type != entity.JobTypeRecomputeBatch) {
		return nil, fmt.Errorf("%w: %s", ErrRecomputeJobNotFound, jobId)
	}
	if err != nil {
		return nil, err
	}
	children, err := r.jobs.ListChildren(ctx, id)
	if err != nil {
		return nil, err
	}

	status := &RecomputeJobStatus{
		JobId:        jobId,
		State:        batchState(batch),
		Total:        int32(len(children)),
		Errors:       []RecomputeJobError{},
		ProcessedIds: []string{},
	}
	if batch.Status == entity.JobStatusFailed {
		status.Errors = append(status.Errors, RecomputeJobError{ErrorText: batch.Error})
	}
	for _, c := range children {
		if !c.Status.Terminal() {
			continue
		}
		target := ""
		if p := c.Params.Recompute; p != nil && p.TargetImageId != nil {
			target = p.TargetImageId.String()
		}
		status.Processed++
		status.ProcessedIds = append(status.ProcessedIds, target)
		if c.Status == entity.JobStatusFailed {
			status.Errors = append(status.Errors, RecomputeJobError{ObjectId: target, ErrorText: c.Error})
		}
	}
	return status, nil
}

func batchState(j *entity.Job) RecomputeState {
	switch j.Status {
	case entity.JobStatusNew:
		return RecomputeStatePending
	case entity.JobStatusDone, entity.JobStatusDuplicate:
		return RecomputeStateDone
	case entity.JobStatusFailed:
		return RecomputeStateFailed
	default:
		return RecomputeStateRunning
	}
}

func NewRecomputeService(engine job.Engine, jobs storage2.JobStorage) RecomputeService {
	return &RecomputeServiceImpl{engine: engine, jobs: jobs}
}
