package entity

import (
	"time"

	"github.com/google/uuid"
)

type ActionType string

const (
	ActionExtractThumbnail ActionType = "extract_thumbnail"
	ActionConvertToMp4     ActionType = "convert_to_mp4"
	ActionSliceVideo       ActionType = "slice_video"
	ActionExtractAudio     ActionType = "extract_audio"
	// ActionProbe reads the size of a media file; it uploads nothing.
	ActionProbe ActionType = "probe"
)

type JobRequest struct {
	InputS3Path      string
	RetentionSeconds int32
	Action           ActionType

	// slice_video only
	IntervalSeconds int32
	OverlapSeconds  int32
}

type SliceResult struct {
	S3Path    string
	StartTime int
	EndTime   int
}

type JobResult struct {
	// extract_thumbnail / convert_to_mp4 / extract_audio; empty for
	// extract_audio of a video without audio.
	OutputS3Path string `json:",omitempty"`
	// slice_video
	Slices []SliceResult `json:",omitempty"`
	// probe
	Width           int     `json:",omitempty"`
	Height          int     `json:",omitempty"`
	DurationSeconds float64 `json:",omitempty"`
}

type JobStatus string

const (
	// JobStatusCreated is a job not finished yet; it is running while its lease is live.
	JobStatusCreated   JobStatus = "created"
	JobStatusCompleted JobStatus = "completed"
	JobStatusFailed    JobStatus = "failed"
)

// CleanupClaim is a job leased for cleanup. ExportDue: its export objects
// are due too (the job failed, or its TTL after it finished has passed).
type CleanupClaim struct {
	Id        uuid.UUID
	ExportDue bool
}

type FfmpegJob struct {
	Id     uuid.UUID  `gorm:"type:uuid;primaryKey"`
	Action ActionType `gorm:"not null"`
	// InputS3Path is owned by the caller; the job never deletes it.
	InputS3Path     string `gorm:"not null"`
	IntervalSeconds int32
	OverlapSeconds  int32
	Status          JobStatus `gorm:"not null"`
	StartDate       time.Time
	// TtlSeconds < 0 means the job never expires.
	TtlSeconds int64
	// Attempts counts the runs of the job; one cut short by a graceful
	// shutdown is not counted.
	Attempts int
	// FinishedAt is when the job completed or failed.
	FinishedAt *time.Time
	// Cleaned: all the objects the job owns (job_object) are deleted.
	Cleaned bool
	// Result holds the output paths. The outputs are export objects of the
	// job in job_object, deleted at FinishedAt + TTL.
	Result JobResult `gorm:"serializer:json"`
	Error  string
	// LockedBy and LockedUntil are the lease of the pod processing the job.
	LockedBy    *string
	LockedUntil *time.Time
	// Reply marks a job submitted via Kafka: its result is published to the
	// response topic once it is finished. ReplySentAt is nil until then.
	Reply       bool
	ReplySentAt *time.Time
}

func (FfmpegJob) TableName() string { return "ffmpeg_job" }
