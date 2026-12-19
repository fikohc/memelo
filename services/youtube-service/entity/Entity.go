package entity

import (
	"time"

	"github.com/fikohc/memelo/common/temp"
	"github.com/google/uuid"
)

type DownloadRequest struct {
	YoutubeURL       string
	RetentionSeconds int32
}

type VideoDownloadResult struct {
	S3Path   string
	MimeType string
	S3Data   temp.S3BackedData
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

type DownloadJob struct {
	Id        uuid.UUID `gorm:"type:uuid;primaryKey"`
	Url       string    `gorm:"not null"`
	Status    JobStatus `gorm:"not null"`
	StartDate time.Time
	// TtlSeconds < 0 means the job never expires.
	TtlSeconds int64
	// FinishedAt is when the job completed or failed.
	FinishedAt *time.Time
	// Cleaned: all the objects the job owns (job_object) are deleted.
	Cleaned bool
	// S3Path is the temp-bucket path of the download, an export object of
	// the job in job_object, deleted at FinishedAt + TTL.
	S3Path   string
	MimeType string
	Error    string
	// Attempts counts the runs of the job; one cut short by a graceful
	// shutdown is not counted.
	Attempts int
	// LockedBy and LockedUntil are the lease of the pod processing the job.
	LockedBy    *string
	LockedUntil *time.Time
	// Reply marks a job submitted via Kafka: its result is published to the
	// response topic once it is finished. ReplySentAt is nil until then.
	Reply       bool
	ReplySentAt *time.Time
}

func (DownloadJob) TableName() string { return "download_job" }
