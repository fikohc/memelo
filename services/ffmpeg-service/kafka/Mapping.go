package kafka

import (
	"errors"
	"fmt"

	"github.com/fikohc/memelo/ffmpeg-service/entity"
	v1 "github.com/fikohc/memelo/gen/proto/v1"
	"github.com/google/uuid"
)

// errInvalidJobId marks a request without a usable job id: there is nobody
// to send the rejection to.
var errInvalidJobId = errors.New("invalid job_id")

// toJobRequest maps and validates a request event. A request with a valid job
// id but an invalid body returns that id along with the error.
func toJobRequest(ev *v1.FfmpegJobRequestEvent) (uuid.UUID, entity.JobRequest, error) {
	jobId, err := uuid.Parse(ev.JobId)
	if err != nil || jobId == uuid.Nil {
		return uuid.Nil, entity.JobRequest{}, fmt.Errorf("%w %q", errInvalidJobId, ev.JobId)
	}
	if ev.InputS3Path == "" {
		return jobId, entity.JobRequest{}, fmt.Errorf("input_s3_path is required")
	}

	req := entity.JobRequest{
		InputS3Path:      ev.InputS3Path,
		RetentionSeconds: ev.RetentionSeconds,
	}
	switch action := ev.Action.(type) {
	case *v1.FfmpegJobRequestEvent_ExtractThumbnail:
		req.Action = entity.ActionExtractThumbnail
	case *v1.FfmpegJobRequestEvent_ConvertToMp4:
		req.Action = entity.ActionConvertToMp4
	case *v1.FfmpegJobRequestEvent_ExtractAudio:
		req.Action = entity.ActionExtractAudio
	case *v1.FfmpegJobRequestEvent_Probe:
		req.Action = entity.ActionProbe
	case *v1.FfmpegJobRequestEvent_SliceVideo:
		if action.SliceVideo.IntervalSeconds <= action.SliceVideo.OverlapSeconds {
			return jobId, entity.JobRequest{}, fmt.Errorf("interval_seconds (%d) must be greater than overlap_seconds (%d)",
				action.SliceVideo.IntervalSeconds, action.SliceVideo.OverlapSeconds)
		}
		req.Action = entity.ActionSliceVideo
		req.IntervalSeconds = action.SliceVideo.IntervalSeconds
		req.OverlapSeconds = action.SliceVideo.OverlapSeconds
	default:
		return jobId, entity.JobRequest{}, fmt.Errorf("action is required")
	}
	return jobId, req, nil
}

// toResultEvent maps a finished job to its result event.
func toResultEvent(job *entity.FfmpegJob) *v1.FfmpegJobResultEvent {
	ev := &v1.FfmpegJobResultEvent{
		JobId: job.Id.String(),
		State: toResultState(job),
	}
	if job.Status == entity.JobStatusCompleted {
		if job.Result.OutputS3Path != "" {
			ev.OutputS3Path = &job.Result.OutputS3Path
		}
		if job.Result.Width > 0 && job.Result.Height > 0 {
			ev.MediaInfo = &v1.MediaInfo{
				Width:           int32(job.Result.Width),
				Height:          int32(job.Result.Height),
				DurationSeconds: job.Result.DurationSeconds,
			}
		}
		for _, slice := range job.Result.Slices {
			ev.Slices = append(ev.Slices, &v1.VideoSliceResult{
				S3Path:           slice.S3Path,
				StartTimeSeconds: int32(slice.StartTime),
				EndTimeSeconds:   int32(slice.EndTime),
			})
		}
	}
	if job.Error != "" {
		ev.Error = &job.Error
	}
	return ev
}

// toResultState: a cleaned job's outputs are gone (CLEANED), except a failed
// job's, which keeps its error.
func toResultState(job *entity.FfmpegJob) v1.FfmpegJobState {
	if job.Cleaned && job.Status != entity.JobStatusFailed {
		return v1.FfmpegJobState_FFMPEG_JOB_STATE_CLEANED
	}
	switch job.Status {
	case entity.JobStatusCompleted:
		return v1.FfmpegJobState_FFMPEG_JOB_STATE_DONE
	case entity.JobStatusFailed:
		return v1.FfmpegJobState_FFMPEG_JOB_STATE_FAILED
	case entity.JobStatusCreated:
		return v1.FfmpegJobState_FFMPEG_JOB_STATE_PENDING
	default:
		return v1.FfmpegJobState_FFMPEG_JOB_STATE_UNSPECIFIED
	}
}
