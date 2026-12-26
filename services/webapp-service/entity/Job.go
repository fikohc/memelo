package entity

import (
	"time"

	"github.com/google/uuid"
)

// JobType is what a job asks storage-service for.
type JobType string

const (
	// JobTypeCreateMeme creates a meme from an upload.
	JobTypeCreateMeme JobType = "create_meme"
	// JobTypeUpdateMedia replaces the original or the thumbnail of a meme.
	JobTypeUpdateMedia JobType = "update_media"
	// JobTypeRecompute recomputes a meme from its stored original. If the
	// meme turns out a duplicate, storage-service deletes it: the job ends
	// Duplicate, with MemeId the meme kept.
	JobTypeRecompute JobType = "recompute"
)

// MediaType is the type of a meme.
type MediaType string

const (
	MediaTypeImage MediaType = "image"
	MediaTypeVideo MediaType = "video"
)

// MediaField is the media of a meme an update_media job replaces.
type MediaField string

const (
	MediaFieldOriginal  MediaField = "original"
	MediaFieldThumbnail MediaField = "thumbnail"
)

// JobStatus is the state a job is in.
type JobStatus string

const (
	JobStatusNew     JobStatus = "new"
	JobStatusStoring JobStatus = "storing"
	JobStatusDone    JobStatus = "done"
	JobStatusFailed  JobStatus = "failed"
)

// TerminalStatuses are the statuses a job never leaves.
var TerminalStatuses = []JobStatus{JobStatusDone, JobStatusFailed}

func (s JobStatus) Terminal() bool { return s == JobStatusDone || s == JobStatusFailed }

// RequestKind is the service a job's outstanding request went to.
type RequestKind string

const RequestKindStorage RequestKind = "storage"

// ResponseState is the outcome storage-service reported for a request.
type ResponseState string

const (
	ResponseStateDone      ResponseState = "done"
	ResponseStateDuplicate ResponseState = "duplicate"
	ResponseStateFailed    ResponseState = "failed"
)

// JobResponse is storage-service's answer to a job's request.
type JobResponse struct {
	State  ResponseState
	MemeId *uuid.UUID `json:",omitempty"`
	Error  string     `json:",omitempty"`
}

// Job is a meme created or a meme's media replaced from an upload of the
// browser. It is a state machine run under a lease; the remote state waits
// for a Kafka response without one.
type Job struct {
	Id        uuid.UUID `gorm:"type:uuid;primaryKey"`
	Type      JobType
	MediaType MediaType
	Status    JobStatus
	AccountId uuid.UUID `gorm:"type:uuid"`
	// UserId is the user who submitted the job; nil for jobs from before
	// logins.
	UserId *uuid.UUID `gorm:"type:uuid"`

	// InputS3Path is the browser's upload in the temp bucket; the job owns
	// it (job_object) and its cleanup deletes it.
	InputS3Path string
	MimeType    string
	// Field is the media an update_media job replaces.
	Field MediaField
	// MemeId is the meme an update_media job changes, or the meme a
	// create_meme job created (or duplicates).
	MemeId    *uuid.UUID `gorm:"type:uuid"`
	Duplicate bool
	// Cleaned: the job is finished and all the objects it owns (job_object)
	// are deleted.
	Cleaned bool

	// The outstanding request of the current status, at most one. RequestId
	// is the job id at storage-service, so a re-send runs once there.
	RequestId     *uuid.UUID `gorm:"type:uuid"`
	RequestKind   RequestKind
	RequestSentAt *time.Time
	Response      *JobResponse `gorm:"serializer:json"`

	Error string
	// Attempts counts the failed runs of the current status.
	Attempts int
	RunAfter time.Time
	Deadline *time.Time
	// Waiting marks a job with nothing to do until its response arrives.
	Waiting bool
	// Version is the fencing token: every state write checks and increments it.
	Version     int64
	LockedBy    *string
	LockedUntil *time.Time
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

func (Job) TableName() string { return "webapp_job" }
