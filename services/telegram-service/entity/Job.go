package entity

import (
	"time"

	"github.com/google/uuid"
)

// JobSource is where the media of a job comes from; it picks the state of
// statuses whose work differs (DOWNLOADING).
type JobSource string

const (
	// JobSourceTelegramFile is a photo, video or document sent to the bot.
	JobSourceTelegramFile JobSource = "telegram_file"
	// JobSourceYoutube is a YouTube link sent to the bot.
	JobSourceYoutube JobSource = "youtube"
)

// JobStatus is the state a job is in.
type JobStatus string

const (
	JobStatusNew         JobStatus = "new"
	JobStatusDownloading JobStatus = "downloading"
	JobStatusStoring     JobStatus = "storing"
	JobStatusReplying    JobStatus = "replying"
	JobStatusDone        JobStatus = "done"
	JobStatusFailed      JobStatus = "failed"
)

// TerminalStatuses are the statuses a job never leaves.
var TerminalStatuses = []JobStatus{JobStatusDone, JobStatusFailed}

func (s JobStatus) Terminal() bool { return s == JobStatusDone || s == JobStatusFailed }

// RequestKind is the service a job's outstanding request went to.
type RequestKind string

const (
	RequestKindYoutube RequestKind = "youtube"
	RequestKindStorage RequestKind = "storage"
)

// ResponseState is the outcome another service reported for a request.
type ResponseState string

const (
	ResponseStateDone      ResponseState = "done"
	ResponseStateDuplicate ResponseState = "duplicate"
	ResponseStateFailed    ResponseState = "failed"
	// ResponseStateCleaned: the YouTube download expired before it was used.
	ResponseStateCleaned ResponseState = "cleaned"
)

// JobResponse is the answer to a job's request, from youtube-service or
// storage-service.
type JobResponse struct {
	State    ResponseState
	MemeId   *uuid.UUID `json:",omitempty"`
	S3Path   string     `json:",omitempty"`
	MimeType string     `json:",omitempty"`
	Error    string     `json:",omitempty"`
}

// Job creates a meme from a message sent to the bot. It is a state machine
// run under a lease; remote states wait for a Kafka response without one.
type Job struct {
	Id        uuid.UUID `gorm:"type:uuid;primaryKey"`
	Source    JobSource
	MediaType string
	Status    JobStatus
	AccountId uuid.UUID `gorm:"type:uuid"`

	// The message the job was created from.
	ChatId       int64
	MessageId    int
	UserId       int64
	FileId       string
	FileUniqueId string
	MimeType     string
	YoutubeUrl   string
	// CacheFileId: the file id is sent as cached media in inline results
	// (photos and videos; a document's file id is not accepted there).
	CacheFileId bool

	// ProgressMessageId is the bot's reply that shows the job's state; 0 if
	// it could not be sent. ProgressText is the text last shown in it.
	ProgressMessageId int
	ProgressText      string
	// InputS3Path is the media in the temp bucket: the job's own upload for
	// telegram_file, youtube-service's object for youtube.
	InputS3Path string
	MemeId      *uuid.UUID `gorm:"type:uuid"`
	Duplicate   bool

	// The outstanding request of the current status, at most one. RequestId
	// is the job id at the other service, so a re-send runs once there.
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

	// ResultText is the reply REPLYING built; shown when the job is DONE.
	ResultText string `gorm:"-"`
}

func (Job) TableName() string { return "telegram_job" }

// OwnsInput reports whether the job uploaded its input and must delete it.
func (j *Job) OwnsInput() bool { return j.Source == JobSourceTelegramFile && j.InputS3Path != "" }
