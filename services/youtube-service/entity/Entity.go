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
	// JobStatusCleaned is an expired job whose S3 objects were deleted.
	JobStatusCleaned JobStatus = "cleaned"
)

type DownloadJob struct {
	Id        uuid.UUID `gorm:"type:uuid;primaryKey"`
	Url       string    `gorm:"not null"`
	Status    JobStatus `gorm:"not null"`
	StartDate time.Time
	// TtlSeconds < 0 means the job never expires.
	TtlSeconds int64
	// S3Ids are the temp-bucket paths of the downloaded objects.
	S3Ids    []string `gorm:"serializer:json"`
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
