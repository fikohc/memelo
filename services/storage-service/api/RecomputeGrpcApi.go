package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"connectrpc.com/connect"
	v1 "github.com/fikohc/memelo/gen/proto/v1"
	"github.com/fikohc/memelo/gen/proto/v1/v1connect"
	"github.com/fikohc/memelo/storage-service/service"
	"github.com/google/uuid"
)

type RecomputeGrpcApiImpl struct {
	slogger          *slog.Logger
	recomputeService service.RecomputeService
}

func (r *RecomputeGrpcApiImpl) StartRecompute(ctx context.Context, req *v1.RecomputeRequest) (*v1.RecomputeJob, error) {
	accountId, err := uuid.Parse(req.AccountId)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("account_id must be a UUID: %q", req.AccountId))
	}
	memeId, err := uuid.Parse(req.MemeId)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("meme_id must be a UUID: %q", req.MemeId))
	}
	if req.Options == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("options are required"))
	}

	jobId, err := r.recomputeService.Start(ctx, accountId, memeId, RecomputeOptionsFromProto(req.Options))
	switch {
	case errors.Is(err, service.ErrNothingToRecompute):
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	case errors.Is(err, service.ErrMemeNotFound):
		return nil, connect.NewError(connect.CodeNotFound, err)
	case err != nil:
		return nil, fmt.Errorf("start recompute failed: %w", err)
	}
	return &v1.RecomputeJob{JobId: jobId}, nil
}

func (r *RecomputeGrpcApiImpl) GetRecomputeJobStatus(ctx context.Context, req *v1.RecomputeJob) (*v1.RecomputeJobStatus, error) {
	st, err := r.recomputeService.GetJobStatus(ctx, req.JobId)
	if errors.Is(err, service.ErrRecomputeJobNotFound) {
		return nil, connect.NewError(connect.CodeNotFound, err)
	}
	if err != nil {
		return nil, fmt.Errorf("get recompute status failed: %w", err)
	}

	resp := &v1.RecomputeJobStatus{JobId: st.JobId, State: stateToProto(st.State)}
	if st.MemeId != nil {
		id := st.MemeId.String()
		resp.MemeId = &id
	}
	if st.DeletedMemeId != nil {
		id := st.DeletedMemeId.String()
		resp.DeletedMemeId = &id
	}
	if st.Error != "" {
		resp.Error = &st.Error
	}
	return resp, nil
}

// RecomputeOptionsFromProto maps the proto options; nil is no option.
func RecomputeOptionsFromProto(o *v1.RecomputeOptions) service.RecomputeOptions {
	if o == nil {
		return service.RecomputeOptions{}
	}
	return service.RecomputeOptions{
		ComputeExtractor:    o.ComputeExtractor,
		ComputeEmbedding:    o.ComputeEmbedding,
		CheckDuplicates:     o.CheckDuplicates,
		UpdateStorageItems:  o.UpdateStorageItems,
		IncludeManualEdited: o.IncludeManualEdited,
		ComputeTags:         o.ComputeTags,
	}
}

func stateToProto(s service.RecomputeState) v1.RecomputeJobStatus_State {
	switch s {
	case service.RecomputeStatePending:
		return v1.RecomputeJobStatus_STATE_PENDING
	case service.RecomputeStateRunning:
		return v1.RecomputeJobStatus_STATE_RUNNING
	case service.RecomputeStateDone:
		return v1.RecomputeJobStatus_STATE_DONE
	case service.RecomputeStateFailed:
		return v1.RecomputeJobStatus_STATE_FAILED
	case service.RecomputeStateDuplicate:
		return v1.RecomputeJobStatus_STATE_DUPLICATE
	case service.RecomputeStateSkipped:
		return v1.RecomputeJobStatus_STATE_SKIPPED
	default:
		return v1.RecomputeJobStatus_STATE_UNSPECIFIED
	}
}

func NewRecomputeGrpcApi(svc service.RecomputeService) v1connect.RecomputeServiceHandler {
	return &RecomputeGrpcApiImpl{
		slogger:          slog.With("service", "RecomputeGrpcApi"),
		recomputeService: svc,
	}
}
