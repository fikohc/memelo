package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/fikohc/memelo/common/helper"
	commonservice "github.com/fikohc/memelo/common/service"
	"github.com/fikohc/memelo/webapp/entity"
	"github.com/fikohc/memelo/webapp/service/job"
	"github.com/fikohc/memelo/webapp/storage"
)

// --- NEW: the job takes the browser's upload over ----------------------------

type newState struct {
	tmp commonservice.TmpDataService
	log *slog.Logger
}

// NewNewJobState runs in the job's scope: wrapping the upload as internal
// reserves it in the job's ledger, so the job's cleanup deletes it once the
// job is finished.
func NewNewJobState(tmp commonservice.TmpDataService) job.State {
	return &newState{tmp: tmp, log: slog.With("service", "NewJobState")}
}

func (s *newState) Spec() job.StateSpec { return job.StateSpec{Status: entity.JobStatusNew} }

func (s *newState) Run(ctx context.Context, j *entity.Job) (job.Outcome, error) {
	if j.Type == entity.JobTypeRecompute {
		// No upload: storage-service reads the stored original.
		return job.Next(), nil
	}
	upload, err := s.tmp.WrapInternalS3Path(ctx, j.InputS3Path)
	if errors.Is(err, storage.ErrObjectOwnedByOtherJob) {
		return job.Outcome{}, job.Permanentf("the upload belongs to another job")
	}
	if err != nil {
		return job.Outcome{}, fmt.Errorf("take the upload over: %w", err)
	}
	// In the job scope Close keeps the object.
	helper.QuietClose(upload, s.log)
	return job.Next(), nil
}

// --- STORING: storage-service creates, recomputes or replaces the media -----

type storingState struct{}

func NewStoringJobState() job.State { return &storingState{} }

func (s *storingState) Spec() job.StateSpec      { return job.StateSpec{Status: entity.JobStatusStoring} }
func (s *storingState) Kind() entity.RequestKind { return entity.RequestKindStorage }

func (s *storingState) OnResponse(_ context.Context, j *entity.Job, resp *entity.JobResponse) (job.Outcome, error) {
	switch resp.State {
	case entity.ResponseStateDone, entity.ResponseStateDuplicate:
	default:
		return job.Outcome{}, job.Permanentf("storage failed: %s", resp.Error)
	}
	if resp.MemeId == nil {
		return job.Outcome{}, job.Permanentf("storage failed: no meme id in the result")
	}
	j.MemeId = resp.MemeId
	j.Duplicate = resp.State == entity.ResponseStateDuplicate
	return job.Next(), nil
}
