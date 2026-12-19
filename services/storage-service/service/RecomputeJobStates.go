package service

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/service/job"
	"github.com/fikohc/memelo/storage-service/storage"
	"github.com/google/uuid"
)

// States of recompute_batch jobs: NEW → LISTING → WAITING_CHILDREN → DONE.

const recomputePageSize = 50

func batchSpec(status entity.JobStatus) job.StateSpec {
	return job.StateSpec{Status: status, Types: []entity.JobType{entity.JobTypeRecomputeBatch}}
}

type batchNewState struct{}

func (batchNewState) Spec() job.StateSpec      { return batchSpec(entity.JobStatusNew) }
func (batchNewState) Applies(*entity.Job) bool { return true }
func (batchNewState) Run(context.Context, *job.JobContext) (job.Outcome, error) {
	return job.Next(), nil
}

// listingState pages through the batch's query and creates one
// recompute_item per meme. Each page is checkpointed with its children, and
// child ids derive from (batch, meme), so a crash resumes without duplicates.
type listingState struct {
	metadata storage.MetadataStorageService
	log      *slog.Logger
}

func (s *listingState) Spec() job.StateSpec      { return batchSpec(entity.JobStatusListing) }
func (s *listingState) Applies(*entity.Job) bool { return true }
func (s *listingState) Run(ctx context.Context, jc *job.JobContext) (job.Outcome, error) {
	j, d := jc.Job, &jc.Job.Data
	if j.Params.Recompute == nil {
		return job.Outcome{}, job.Permanentf("recompute batch without params")
	}
	opts := j.Params.Recompute.RecomputeJobOptions
	query := j.Params.Recompute.Query
	if query == nil {
		query = map[string]any{"match_all": map[string]any{}}
	}

	for {
		page, nextKey, err := s.metadata.QueryByRaw(ctx, query, d.Cursor, recomputePageSize)
		if err != nil {
			return job.Outcome{}, fmt.Errorf("recompute: pagination failed: %w", err)
		}

		children := make([]entity.Job, 0, len(page))
		for _, meta := range page {
			imageId := meta.ImageId
			parentId := j.Id
			children = append(children, entity.Job{
				Id:        uuid.NewSHA1(j.Id, imageId[:]),
				Type:      entity.JobTypeRecomputeItem,
				MediaType: meta.Type,
				ParentId:  &parentId,
				AccountId: meta.AccountId,
				Params: entity.JobParams{Recompute: &entity.RecomputeParams{
					RecomputeJobOptions: opts,
					TargetImageId:       &imageId,
				}},
			})
		}
		d.ListedCount += len(page)
		last := len(page) < recomputePageSize
		if !last {
			d.Cursor = nextKey
		}
		if err := jc.Checkpoint(ctx, children...); err != nil {
			return job.Outcome{}, err
		}
		if last {
			s.log.InfoContext(ctx, "recompute: listing done", "jobId", j.Id, "total", d.ListedCount)
			return job.Next(), nil
		}
	}
}

// waitingChildrenState waits without a lease: every finished child wakes
// the batch, which is done once no child is unfinished.
type waitingChildrenState struct {
	ledger storage.JobStorage
}

func (s *waitingChildrenState) Spec() job.StateSpec {
	return batchSpec(entity.JobStatusWaitingChildren)
}
func (s *waitingChildrenState) Applies(*entity.Job) bool { return true }
func (s *waitingChildrenState) Send(context.Context, *job.JobContext) ([]job.OutboundRequest, error) {
	return nil, nil
}
func (s *waitingChildrenState) OnResponse(context.Context, *job.JobContext, *entity.JobRequest) error {
	return nil
}
func (s *waitingChildrenState) Done(ctx context.Context, jc *job.JobContext) (job.Outcome, error) {
	counts, err := s.ledger.CountChildren(ctx, jc.Job.Id)
	if err != nil {
		return job.Outcome{}, err
	}
	if counts.Finished < counts.Total {
		return job.Wait(), nil
	}
	return job.Next(), nil
}

func NewBatchNewJobState() job.State { return batchNewState{} }

func NewListingJobState(metadata storage.MetadataStorageService) job.State {
	return &listingState{metadata: metadata, log: slog.With("state", "listing")}
}

func NewWaitingChildrenJobState(ledger storage.JobStorage) job.State {
	return &waitingChildrenState{ledger: ledger}
}
