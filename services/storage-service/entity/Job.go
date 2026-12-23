package entity

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

type JobType string

const (
	// JobTypeCreateMeme stores one new media object.
	JobTypeCreateMeme JobType = "create_meme"
	// JobTypeRecomputeItem recomputes one stored media object.
	JobTypeRecomputeItem JobType = "recompute_item"
	// JobTypeUpdateMedia replaces the original or the thumbnail of a meme.
	JobTypeUpdateMedia JobType = "update_media"
	// JobTypeAction is the root job of an action: it creates child jobs and
	// waits for them (package service/action).
	JobTypeAction JobType = "action"
)

type JobStatus string

// Statuses of media jobs (create_meme, recompute_item, update_media); see
// the flows of package job for their order.
const (
	JobStatusNew        JobStatus = "new"
	JobStatusHashing    JobStatus = "hashing"
	JobStatusEncoding   JobStatus = "encoding"
	JobStatusProcessing JobStatus = "processing"
	// JobStatusFraming extracts video frames by ffmpeg: per slice for
	// embedders that embed frames, or one to size a replaced video.
	JobStatusFraming       JobStatus = "framing"
	JobStatusEmbedding     JobStatus = "embedding"
	JobStatusDeduplicating JobStatus = "deduplicating"
	// JobStatusComparing decides which meme of a duplicate pair found by a
	// recompute is deleted: the one of lower resolution, else the older.
	JobStatusComparing  JobStatus = "comparing"
	JobStatusExtracting JobStatus = "extracting"
	// JobStatusTagging scores the tag vocabulary against an image with the
	// decision model.
	JobStatusTagging JobStatus = "tagging"
	// JobStatusAudioExtracting asks ffmpeg for the audio of the video slices
	// with music that go to music recognition.
	JobStatusAudioExtracting JobStatus = "audio_extracting"
	// JobStatusRecognizingMusic recognizes songs in that audio.
	JobStatusRecognizingMusic JobStatus = "recognizing_music"
	JobStatusSaving           JobStatus = "saving"
)

// Statuses of action jobs.
const (
	// JobStatusSpawning creates the next child jobs of an action.
	JobStatusSpawning JobStatus = "spawning"
	// JobStatusWaitingChildren waits for children to finish.
	JobStatusWaitingChildren JobStatus = "waiting_children"
)

// Terminal statuses.
const (
	JobStatusDone      JobStatus = "done"
	JobStatusDuplicate JobStatus = "duplicate"
	JobStatusFailed    JobStatus = "failed"
)

func (s JobStatus) Terminal() bool {
	return s == JobStatusDone || s == JobStatusDuplicate || s == JobStatusFailed
}

// TerminalStatuses lists the terminal statuses, for SQL arguments.
var TerminalStatuses = []string{string(JobStatusDone), string(JobStatusDuplicate), string(JobStatusFailed)}

// JobParams are the inputs of a job. Each job type keeps them in a table of
// its own, linked one-to-one by job id; exactly the field of the job's type
// is set. They are written with the job and never change.
type JobParams struct {
	CreateMeme  *CreateMemeParams
	UpdateMedia *UpdateMediaParams
	// Recompute holds the params of recompute items.
	Recompute *RecomputeParams
	Action    *ActionParams
}

// ActionParams are the inputs of an action job: the action's name and its
// own params, as the action validated them.
type ActionParams struct {
	JobId  uuid.UUID `gorm:"type:uuid;primaryKey"`
	Name   string
	Params json.RawMessage `gorm:"type:jsonb"`
}

func (ActionParams) TableName() string { return "action_params" }

// ActionData is the progress of an action job's listing.
type ActionData struct {
	// Cursor is the action's position after the children created so far.
	Cursor string `json:",omitempty"`
	// Listed counts the children created.
	Listed int `json:",omitempty"`
	// Exhausted: the action has no more children to create.
	Exhausted bool `json:",omitempty"`
}

// CreateMemeParams are the inputs of a create_meme job.
type CreateMemeParams struct {
	JobId uuid.UUID `gorm:"type:uuid;primaryKey"`
	// InputS3Path is the caller's input; a job never owns or deletes it.
	InputS3Path string
}

func (CreateMemeParams) TableName() string { return "create_meme_params" }

// MediaField is the stored object an update_media job replaces.
type MediaField string

const (
	MediaFieldOriginal  MediaField = "original"
	MediaFieldThumbnail MediaField = "thumbnail"
)

// UpdateMediaParams are the inputs of an update_media job.
type UpdateMediaParams struct {
	JobId uuid.UUID `gorm:"type:uuid;primaryKey"`
	// TargetImageId is the meme whose media is replaced.
	TargetImageId uuid.UUID `gorm:"type:uuid"`
	Field         MediaField
	// InputS3Path is the caller's input; a job never owns or deletes it.
	InputS3Path string
}

func (UpdateMediaParams) TableName() string { return "update_media_params" }

type RecomputeJobOptions struct {
	ComputeExtractor    bool
	ComputeEmbedding    bool
	UpdateStorageItems  bool
	CheckDuplicates     bool
	IncludeManualEdited bool
	ComputeTags         bool
}

// RecomputeParams are the inputs of a recompute item.
type RecomputeParams struct {
	RecomputeJobOptions `gorm:"embedded"`

	JobId uuid.UUID `gorm:"type:uuid;primaryKey"`
	// TargetImageId is the meme recomputed.
	TargetImageId *uuid.UUID `gorm:"type:uuid"`
}

// WritesEditable: the options overwrite the fields the Edited flag guards
// (the extracted text, the thumbnail). Tags have a flag of their own.
func (o RecomputeJobOptions) WritesEditable() bool {
	return o.ComputeExtractor || o.UpdateStorageItems
}

// WritesOther: the options compute something a user can't edit.
func (o RecomputeJobOptions) WritesOther() bool {
	return o.ComputeEmbedding || o.CheckDuplicates || o.ComputeTags
}

func (RecomputeParams) TableName() string { return "recompute_params" }

// JobSlice is a video slice produced by ffmpeg-service.
type JobSlice struct {
	Number    int
	StartTime int
	EndTime   int
	Path      string
	// FramePath is a frame of the slice, for embedders that embed frames.
	FramePath string `json:",omitempty"`
	// AudioPath is the audio of the slice (mp3), for music recognition.
	AudioPath string `json:",omitempty"`
}

// JobData is the pipeline data a job persists between its statuses. S3 paths
// are temp-bucket paths; whether the job owns an object is recorded in the
// job_object ledger, never here.
type JobData struct {
	// ImageId and S3Id of the meme: generated by create_meme at NEW, so a
	// retried SAVING overwrites the same objects; for recompute the stored ones.
	ImageId uuid.UUID `json:",omitzero"`
	S3Id    uuid.UUID `json:",omitzero"`
	// InputPath is the media read by HASHING and ENCODING: the caller's input
	// for create_meme and update_media, a job-owned copy of the stored
	// original for recompute (also its OriginalPath: nothing is re-encoded).
	InputPath string `json:",omitempty"`
	// MemeCreated is the creation time of the recomputed meme (UnixMicro),
	// for the "delete the older" rule of duplicates.
	MemeCreated int64 `json:",omitempty"`
	// Guarded: the recomputed meme is manually edited and the options don't
	// include edited memes, so no editable field is written.
	Guarded bool `json:",omitempty"`
	// TagsGuarded: the recomputed meme's tags are edited by hand and the
	// options don't include edited memes, so the tags are not recomputed.
	TagsGuarded bool `json:",omitempty"`

	Hash string `json:",omitempty"`
	// OriginalPath is the encoded original: JPEG for images, MP4 for videos.
	OriginalPath  string     `json:",omitempty"`
	ThumbnailPath string     `json:",omitempty"`
	FramePath     string     `json:",omitempty"`
	Slices        []JobSlice `json:",omitempty"`
	OriginalSize  Sizes      `json:",omitzero"`
	ThumbnailSize Sizes      `json:",omitzero"`

	Embedding            []EmbeddingItem       `json:",omitempty"`
	Result               *Result               `json:",omitempty"`
	ResultPerVideoSlices []ResultPerVideoSlice `json:",omitempty"`
	// Tags are the tags TAGGING found: nil if it did not run, empty if it
	// found none (omitzero keeps the two apart).
	Tags []string `json:",omitzero"`
	// DuplicateId is the meme found to be a duplicate of this media.
	DuplicateId *uuid.UUID `json:",omitempty"`
	// DuplicateLoser is which meme of a recompute's duplicate pair is
	// deleted; empty until decided.
	DuplicateLoser DuplicateLoser `json:",omitempty"`
	// DuplicateInputPath is a job-owned temp copy of the duplicate's
	// original, for ffmpeg to probe (videos).
	DuplicateInputPath string `json:",omitempty"`
	// SelfSize and DuplicateSize are the probed sizes of the pair (videos).
	SelfSize      Sizes `json:",omitzero"`
	DuplicateSize Sizes `json:",omitzero"`
	// DeletingMedia are the stored objects of a meme being deleted as a
	// duplicate, recorded before its document is deleted, so a retry still
	// deletes them once the document is gone.
	DeletingMedia *DeletingMedia `json:",omitempty"`

	// Action is the listing progress of an action job.
	Action *ActionData `json:",omitempty"`
}

// DeletingMedia names the stored objects of a deleted meme.
type DeletingMedia struct {
	S3Id uuid.UUID
	Type MetadataType
}

// DuplicateLoser names the meme of a duplicate pair a recompute deletes.
type DuplicateLoser string

const (
	// DuplicateLoserSelf deletes the recomputed meme.
	DuplicateLoserSelf DuplicateLoser = "self"
	// DuplicateLoserOther deletes the meme it duplicates.
	DuplicateLoserOther DuplicateLoser = "other"
)

// JobResult is the outcome of a finished job.
type JobResult struct {
	// MemeId is the created or updated meme (DONE) or the meme it duplicates
	// (DUPLICATE; for a recompute, the recomputed meme was deleted).
	MemeId *uuid.UUID `json:",omitempty"`
	// Skipped marks a recompute item left unchanged, e.g. a manually edited meme.
	Skipped bool `json:",omitempty"`
	// DeletedMemeId is a duplicate a recompute deleted.
	DeletedMemeId *uuid.UUID `json:",omitempty"`
}

type Job struct {
	Id        uuid.UUID `gorm:"type:uuid;primaryKey"`
	Type      JobType
	MediaType MetadataType
	Status    JobStatus
	AccountId uuid.UUID `gorm:"type:uuid"`
	// ParentId is the action job that created this job, if any.
	ParentId *uuid.UUID `gorm:"type:uuid"`
	// Params are stored in the params table of the job's type.
	Params JobParams `gorm:"-"`
	Data   JobData   `gorm:"column:context;serializer:json"`
	Result JobResult `gorm:"serializer:json"`
	Error  string
	// Attempts counts the failed runs of the current status.
	Attempts int
	Deadline *time.Time
	// RunAfter delays the next run after a failed attempt.
	RunAfter time.Time
	// Waiting marks a job with nothing to do until a response wakes it;
	// WakeSeq counts the wake-ups, so a release can't miss one.
	Waiting bool
	WakeSeq int64
	// Version is the fencing token: every state write checks and increments it.
	Version     int64
	LockedBy    *string
	LockedUntil *time.Time
	// Cleaned is false from the terminal transition until the job's owned
	// objects are deleted.
	Cleaned bool
	// Reply marks a job submitted via Kafka: its result is published to the
	// response topic once it is finished. ReplySentAt is nil until then.
	Reply       bool
	ReplySentAt *time.Time
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

func (Job) TableName() string { return "job" }

// FfmpegAction is an ffmpeg-service action requested by a job.
type FfmpegAction string

const (
	FfmpegActionConvertToMp4     FfmpegAction = "convert_to_mp4"
	FfmpegActionSliceVideo       FfmpegAction = "slice_video"
	FfmpegActionExtractThumbnail FfmpegAction = "extract_thumbnail"
	FfmpegActionExtractAudio     FfmpegAction = "extract_audio"
	// FfmpegActionProbe reads the size of a media file; no output object.
	FfmpegActionProbe FfmpegAction = "probe"
)

// FfmpegRequest is the payload of a request to ffmpeg-service.
type FfmpegRequest struct {
	Action          FfmpegAction
	InputS3Path     string
	IntervalSeconds int `json:",omitempty"`
	OverlapSeconds  int `json:",omitempty"`
}

type FfmpegResponseState string

const (
	FfmpegResponseDone    FfmpegResponseState = "done"
	FfmpegResponseFailed  FfmpegResponseState = "failed"
	FfmpegResponseCleaned FfmpegResponseState = "cleaned"
)

// FfmpegResponse is the result of a request to ffmpeg-service. Its output
// objects are owned by ffmpeg-service and deleted after their retention.
type FfmpegResponse struct {
	State        FfmpegResponseState
	OutputS3Path string     `json:",omitempty"`
	Slices       []JobSlice `json:",omitempty"`
	// Width and Height are the result of a probe.
	Width  int    `json:",omitempty"`
	Height int    `json:",omitempty"`
	Error  string `json:",omitempty"`
}

func (r *FfmpegResponse) Ok() bool { return r.State == FfmpegResponseDone }

type JobRequestState string

const (
	// JobRequestPending is stored but not produced yet.
	JobRequestPending JobRequestState = "pending"
	JobRequestSent    JobRequestState = "sent"
	// JobRequestReceived has a response not applied to the job yet.
	JobRequestReceived JobRequestState = "received"
	JobRequestApplied  JobRequestState = "applied"
	// JobRequestIgnored is a request whose response is no longer wanted: its
	// job moved on, or it was retried with a new attempt.
	JobRequestIgnored JobRequestState = "ignored"
)

// JobRequest is a request a job sent to another service: an outbox row until
// it is sent, an inbox row once its response arrives.
type JobRequest struct {
	// Id is the job id at the other service, so a re-send is deduplicated there.
	Id    uuid.UUID `gorm:"type:uuid;primaryKey"`
	JobId uuid.UUID `gorm:"type:uuid"`
	// Status is the job status that sent the request; a response arriving
	// after the job left it is ignored.
	Status JobStatus
	// Kind tells the requests of one status apart, e.g. slice / thumbnail.
	Kind       string
	Attempt    int
	State      JobRequestState
	Payload    FfmpegRequest   `gorm:"serializer:json"`
	Response   *FfmpegResponse `gorm:"serializer:json"`
	Sends      int
	SentAt     *time.Time
	ReceivedAt *time.Time
	Deadline   *time.Time
	CreatedAt  time.Time
}

func (JobRequest) TableName() string { return "job_request" }

type ObjectBucket string

const (
	BucketTemp  ObjectBucket = "temp"
	BucketMedia ObjectBucket = "media"
)

type JobObjectState string

const (
	// JobObjectReserved is owned by the job and deleted once it is finished.
	JobObjectReserved JobObjectState = "reserved"
	// JobObjectReleased was handed over, e.g. to the meme a job created.
	JobObjectReleased JobObjectState = "released"
	JobObjectDeleted  JobObjectState = "deleted"
)

// JobObject is a ledger row: an S3 object a job owns. It is written before the
// object is uploaded, so no owned object exists the ledger doesn't know about.
type JobObject struct {
	Bucket ObjectBucket `gorm:"primaryKey"`
	Path   string       `gorm:"primaryKey"`
	JobId  uuid.UUID    `gorm:"type:uuid"`
	State  JobObjectState
	// Export: handed to another service (deleted at the job's end + TTL).
	Export    bool
	CreatedAt time.Time
}

func (JobObject) TableName() string { return "job_object" }
