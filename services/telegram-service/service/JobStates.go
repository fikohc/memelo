package service

import (
	"context"
	"fmt"
	"io"
	"log/slog"

	"github.com/fikohc/memelo/common/helper"
	commonservice "github.com/fikohc/memelo/common/service"
	"github.com/fikohc/memelo/common/temp"
	"github.com/fikohc/memelo/telegram-service/entity"
	"github.com/fikohc/memelo/telegram-service/service/job"
	tgstorage "github.com/fikohc/memelo/telegram-service/storage"
)

// youtubeMimeType is the only media youtube-service downloads.
const youtubeMimeType = "video/mp4"

func bothSources(status entity.JobStatus) job.StateSpec {
	return job.StateSpec{Status: status, Sources: job.Sources}
}

// --- NEW: the progress message ---------------------------------------------

type newState struct {
	progress *JobProgress
}

func NewNewJobState(progress *JobProgress) job.State { return &newState{progress: progress} }

func (s *newState) Spec() job.StateSpec { return bothSources(entity.JobStatusNew) }
func (s *newState) Run(ctx context.Context, j *entity.Job) (job.Outcome, error) {
	s.progress.Start(ctx, j)
	return job.Next(), nil
}

// --- DOWNLOADING a Telegram file: Telegram -> temp S3 ------------------------

type downloadFileState struct {
	downloader TelegramFileDownloader
	tmp        commonservice.TmpDataService
	log        *slog.Logger
}

func NewDownloadFileJobState(downloader TelegramFileDownloader, tmp commonservice.TmpDataService) job.State {
	return &downloadFileState{downloader: downloader, tmp: tmp, log: slog.With("service", "DownloadFileJobState")}
}

func (s *downloadFileState) Spec() job.StateSpec {
	return job.StateSpec{Status: entity.JobStatusDownloading, Sources: []entity.JobSource{entity.JobSourceTelegramFile}}
}

// Run streams the file over MTProto into the temp bucket. It runs in the job's
// scope, so the upload goes under the job's prefix and is in the job's ledger
// before it is written; the job's cleanup deletes it when the job finishes,
// together with uploads of earlier attempts.
func (s *downloadFileState) Run(ctx context.Context, j *entity.Job) (job.Outcome, error) {
	mimeType := j.MimeType
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}

	pr, pw := io.Pipe()
	go func() {
		pw.CloseWithError(s.downloader.Download(ctx, j.FileId, pw))
	}()
	data, err := temp.DataTemp(pr)
	// Unblocks the downloader if buffering stopped reading early.
	pr.CloseWithError(err)
	if err != nil {
		return job.Outcome{}, fmt.Errorf("download telegram file: %w", err)
	}
	upload, err := s.tmp.WrapData(ctx, mimeType, data)
	if err != nil {
		helper.QuietClose(data, s.log)
		return job.Outcome{}, fmt.Errorf("upload telegram file: %w", err)
	}
	// In the job scope Close frees only the local copy.
	defer helper.QuietClose(upload, s.log)
	path, err := upload.GetS3Path(ctx)
	if err != nil {
		return job.Outcome{}, fmt.Errorf("upload telegram file: %w", err)
	}
	j.InputS3Path = path
	return job.Next(), nil
}

// --- DOWNLOADING a YouTube video: youtube-service ----------------------------

type downloadYoutubeState struct{}

func NewDownloadYoutubeJobState() job.State { return &downloadYoutubeState{} }

func (s *downloadYoutubeState) Spec() job.StateSpec {
	return job.StateSpec{Status: entity.JobStatusDownloading, Sources: []entity.JobSource{entity.JobSourceYoutube}}
}
func (s *downloadYoutubeState) Kind() entity.RequestKind { return entity.RequestKindYoutube }
func (s *downloadYoutubeState) OnResponse(_ context.Context, j *entity.Job, resp *entity.JobResponse) (job.Outcome, error) {
	switch resp.State {
	case entity.ResponseStateDone:
	case entity.ResponseStateCleaned:
		return job.Outcome{}, job.Permanentf("YouTube download expired before it was used")
	default:
		return job.Outcome{}, job.Permanentf("YouTube download failed: %s", resp.Error)
	}
	if resp.MimeType != youtubeMimeType {
		return job.Outcome{}, job.Permanentf("YouTube download failed: unexpected mime type: %s", resp.MimeType)
	}
	if resp.S3Path == "" {
		return job.Outcome{}, job.Permanentf("YouTube download failed: no file")
	}
	// youtube-service owns the object and deletes it after its retention.
	j.InputS3Path = resp.S3Path
	return job.Next(), nil
}

// --- STORING: storage-service creates the meme ------------------------------

type storingState struct{}

func NewStoringJobState() job.State { return &storingState{} }

func (s *storingState) Spec() job.StateSpec      { return bothSources(entity.JobStatusStoring) }
func (s *storingState) Kind() entity.RequestKind { return entity.RequestKindStorage }
func (s *storingState) OnResponse(_ context.Context, j *entity.Job, resp *entity.JobResponse) (job.Outcome, error) {
	switch resp.State {
	case entity.ResponseStateDone, entity.ResponseStateDuplicate:
	default:
		return job.Outcome{}, job.Permanentf("saving the meme failed: %s", resp.Error)
	}
	if resp.MemeId == nil {
		return job.Outcome{}, job.Permanentf("saving the meme failed: no meme id in the result")
	}
	j.MemeId = resp.MemeId
	j.Duplicate = resp.State == entity.ResponseStateDuplicate
	return job.Next(), nil
}

// --- REPLYING: the result for the user --------------------------------------

type replyingState struct {
	storage    StorageConnector
	sizeProber MediaSizeProber
	mediaCache tgstorage.MediaFileCacheStorage
	log        *slog.Logger
}

func NewReplyingJobState(
	storage StorageConnector,
	sizeProber MediaSizeProber,
	mediaCache tgstorage.MediaFileCacheStorage,
) job.State {
	return &replyingState{
		storage: storage, sizeProber: sizeProber, mediaCache: mediaCache,
		log: slog.With("service", "ReplyingJobState"),
	}
}

func (s *replyingState) Spec() job.StateSpec { return bothSources(entity.JobStatusReplying) }

// Run reads the stored meme, caches the file id the user sent and deletes the
// job's own upload; the result is shown when the job is DONE.
func (s *replyingState) Run(ctx context.Context, j *entity.Job) (job.Outcome, error) {
	if j.MemeId == nil {
		return job.Outcome{}, job.Permanentf("no meme to reply with")
	}
	meme, err := s.storage.GetMeme(ctx, j.AccountId, *j.MemeId)
	if err != nil {
		return job.Outcome{}, err
	}
	meme.DuplicateStatus = newStatus
	if j.Duplicate {
		meme.DuplicateStatus = duplicateStatus
	}
	if j.CacheFileId && !j.Duplicate {
		s.cacheFileId(ctx, j, meme)
	}
	j.ResultText = memeCreatedResponse(meme).Message
	s.log.InfoContext(ctx, "Meme created", "jobId", j.Id, "memeId", meme.Id, "duplicate", j.Duplicate)
	return job.Next(), nil
}

// cacheFileId stores the file_id of media the user sent, so inline results
// can send it as cached media without a service chat upload. The size stored
// is that of the media in S3, which storage-service may have converted, not
// the size of the file the user sent.
func (s *replyingState) cacheFileId(ctx context.Context, j *entity.Job, meme *entity.MemeCreateResult) {
	var size int64
	if meme.MediaUrl == "" {
		s.log.WarnContext(ctx, "Created meme has no media url, caching file id without size", "memeId", meme.Id)
	} else if s3Size, err := s.sizeProber.Size(ctx, meme.MediaUrl); err != nil {
		s.log.WarnContext(ctx, "Failed to get S3 media size, caching file id without size", "memeId", meme.Id, "error", err)
	} else {
		size = s3Size
	}

	err := s.mediaCache.Save(ctx, &entity.MediaFileCache{
		MemeId:       meme.Id,
		Type:         j.MediaType,
		FileId:       j.FileId,
		FileUniqueId: j.FileUniqueId,
		Size:         size,
	})
	if err != nil {
		s.log.ErrorContext(ctx, "Failed to cache media file id", "memeId", meme.Id, "error", err)
	}
}
