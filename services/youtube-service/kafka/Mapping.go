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
		State: toResultState(job.Status),
	}
	if job.Status == entity.JobStatusCompleted {
		if len(job.S3Ids) > 0 {
			ev.S3Path = &job.S3Ids[0]
		}
		ev.MimeType = &job.MimeType
	}
	if job.Error != "" {
		ev.Error = &job.Error
	}
	return ev
}

func toResultState(status entity.JobStatus) v1.DownloadJobState {
	switch status {
	case entity.JobStatusCompleted:
		return v1.DownloadJobState_JOB_STATE_DONE
	case entity.JobStatusFailed:
		return v1.DownloadJobState_JOB_STATE_FAILED
	case entity.JobStatusCleaned:
		return v1.DownloadJobState_JOB_STATE_CLEANED
	case entity.JobStatusCreated:
		return v1.DownloadJobState_JOB_STATE_PENDING
	default:
		return v1.DownloadJobState_JOB_STATE_UNSPECIFIED
	}
}
