package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/fikohc/memelo/gen/proto/v1"
	"github.com/fikohc/memelo/youtube-service/entity"
	"github.com/fikohc/memelo/youtube-service/service"
	"github.com/google/uuid"
)

type YouTubeServiceApi struct {
	jobService service.VideoJobService
	log        *slog.Logger
}

func (api *YouTubeServiceApi) DownloadVideoAsync(ctx context.Context, req *v1.DownloadVideoRequest) (*v1.DownloadVideoAsyncResponse, error) {
	dlReq, err := api.parseRequest(req)
	if err != nil {
		return nil, err
	}

	jobId, err := api.jobService.CreateJob(ctx, dlReq)
	if err != nil {
		api.log.ErrorContext(ctx, "DownloadVideoAsync failed to create job", "url", req.YoutubeUrl, "error", err)
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	return &v1.DownloadVideoAsyncResponse{JobId: jobId.String()}, nil
}

func (api *YouTubeServiceApi) GetDownloadJobStatus(ctx context.Context, req *v1.GetDownloadJobStatusRequest) (*v1.GetDownloadJobStatusResponse, error) {
	if req.JobId == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("job_id is required"))
	}
	jobId, err := uuid.Parse(req.JobId)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid job_id: %w", err))
	}

	job, err := api.jobService.GetJob(ctx, jobId)
	if errors.Is(err, service.ErrJobNotFound) {
		return nil, connect.NewError(connect.CodeNotFound, err)
	}
	if err != nil {
		api.log.ErrorContext(ctx, "GetDownloadJobStatus failed", "jobId", req.JobId, "error", err)
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	resp := &v1.GetDownloadJobStatusResponse{
		JobId: job.Id.String(),
		State: toProtoJobState(job),
	}

	if job.Status == entity.JobStatusCompleted {
		if len(job.S3Ids) > 0 {
			resp.S3Path = &job.S3Ids[0]
		}
		resp.MimeType = &job.MimeType
	}

	if job.Error != "" {
		resp.Error = &job.Error
	}

	return resp, nil
}

func (api *YouTubeServiceApi) parseRequest(req *v1.DownloadVideoRequest) (entity.DownloadRequest, error) {
	if req.YoutubeUrl == "" {
		return entity.DownloadRequest{}, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("youtube_url is required"))
	}
	return entity.DownloadRequest{
		YoutubeURL:       req.YoutubeUrl,
		RetentionSeconds: req.RetentionSeconds,
	}, nil
}

func toProtoJobState(job *entity.DownloadJob) v1.DownloadJobState {
	switch job.Status {
	case entity.JobStatusCreated:
		// An unfinished job is running while some pod holds a live lease on it.
		if job.LockedUntil != nil && job.LockedUntil.After(time.Now()) {
			return v1.DownloadJobState_JOB_STATE_RUNNING
		}
		return v1.DownloadJobState_JOB_STATE_PENDING
	case entity.JobStatusCompleted:
		return v1.DownloadJobState_JOB_STATE_DONE
	case entity.JobStatusFailed:
		return v1.DownloadJobState_JOB_STATE_FAILED
	case entity.JobStatusCleaned:
		return v1.DownloadJobState_JOB_STATE_CLEANED
	default:
		return v1.DownloadJobState_JOB_STATE_UNSPECIFIED
	}
}

func NewYouTubeServiceApi(jobService service.VideoJobService) (*YouTubeServiceApi, error) {
	return &YouTubeServiceApi{
		jobService: jobService,
		log:        slog.With("service", "YouTubeServiceApi"),
	}, nil
}
