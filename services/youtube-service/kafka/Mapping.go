package kafka

import (
	"errors"
	"fmt"

	v1 "github.com/fikohc/memelo/gen/proto/v1"
	"github.com/fikohc/memelo/youtube-service/entity"
	"github.com/google/uuid"
)

// errInvalidJobId marks a request without a usable job id: there is nobody
// to send the rejection to.
var errInvalidJobId = errors.New("invalid job_id")

// toDownloadRequest maps and validates a request event. A request with a valid
// job id but an invalid body returns that id along with the error.
func toDownloadRequest(ev *v1.DownloadVideoRequestEvent) (uuid.UUID, entity.DownloadRequest, error) {
	jobId, err := uuid.Parse(ev.JobId)
	if err != nil || jobId == uuid.Nil {
		return uuid.Nil, entity.DownloadRequest{}, fmt.Errorf("%w %q", errInvalidJobId, ev.JobId)
	}
	if ev.YoutubeUrl == "" {
		return jobId, entity.DownloadRequest{}, fmt.Errorf("youtube_url is required")
	}
	return jobId, entity.DownloadRequest{
		YoutubeURL:       ev.YoutubeUrl,
		RetentionSeconds: ev.RetentionSeconds,
	}, nil
}

// toResultEvent maps a finished job to its result event.
func toResultEvent(job *entity.DownloadJob) *v1.DownloadVideoResultEvent {
	ev := &v1.DownloadVideoResultEvent{
		JobId: job.Id.String(),
		State: toResultState(job),
	}
	if job.Status == entity.JobStatusCompleted {
		if job.S3Path != "" {
			ev.S3Path = &job.S3Path
		}
		ev.MimeType = &job.MimeType
	}
	if job.Error != "" {
		ev.Error = &job.Error
	}
	return ev
}

// toResultState: a cleaned job's download is gone (CLEANED), except a failed
// job's, which keeps its error.
func toResultState(job *entity.DownloadJob) v1.DownloadJobState {
	if job.Cleaned && job.Status != entity.JobStatusFailed {
		return v1.DownloadJobState_JOB_STATE_CLEANED
	}
	switch job.Status {
	case entity.JobStatusCompleted:
		return v1.DownloadJobState_JOB_STATE_DONE
	case entity.JobStatusFailed:
		return v1.DownloadJobState_JOB_STATE_FAILED
	case entity.JobStatusCreated:
		return v1.DownloadJobState_JOB_STATE_PENDING
	default:
		return v1.DownloadJobState_JOB_STATE_UNSPECIFIED
	}
}
