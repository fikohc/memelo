package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/fikohc/memelo/webapp/entity"
	"github.com/fikohc/memelo/webapp/service/job"
	"github.com/google/uuid"
)

var (
	ErrInvalidToken   = errors.New("invalid or expired upload token")
	ErrInvalidRequest = errors.New("invalid request")
	ErrJobNotFound    = errors.New("job not found")
)

// jobIdNamespace makes job ids from their request: the same request again
// finds the job it created.
var jobIdNamespace = uuid.MustParse("6f0b8a52-3c1e-4d43-9a5e-1b7c2f0d9e41")

// JobResult is a job as the browser polls it.
type JobResult struct {
	Id        string
	Type      string
	Status    string
	Done      bool
	Failed    bool
	Duplicate bool
	Error     string
	MemeId    string
	// Meme is the meme once the job is done; nil until then, or if it
	// couldn't be read.
	Meme *MemeResult
}

// MemeJobService submits the jobs that create a meme or replace a meme's
// media from an upload, and reports them. A job runs as the user's own
// account and changes only memes of it; only the user's own jobs are found.
type MemeJobService interface {
	SubmitCreate(ctx context.Context, p Principal, token string) (jobId string, err error)
	SubmitUpdateMedia(ctx context.Context, p Principal, memeId, field, token string) (jobId string, err error)
	// SubmitRecompute recomputes a meme; every call is a new job.
	SubmitRecompute(ctx context.Context, p Principal, memeId string) (jobId string, err error)
	GetJob(ctx context.Context, p Principal, id string) (*JobResult, error)
}

type memeJobService struct {
	engine   job.Engine
	upload   UploadService
	proxy    StorageProxy
	accounts Accounts
	log      *slog.Logger
}

func NewMemeJobService(engine job.Engine, upload UploadService, proxy StorageProxy, accounts Accounts) MemeJobService {
	return &memeJobService{engine: engine, upload: upload, proxy: proxy, accounts: accounts, log: slog.With("service", "meme_job_service")}
}

func (s *memeJobService) SubmitCreate(ctx context.Context, p Principal, token string) (string, error) {
	s3path, mime, err := s.upload.DecodeUploadToken(token)
	if err != nil {
		return "", ErrInvalidToken
	}
	j := &entity.Job{
		Id:          uuid.NewSHA1(jobIdNamespace, []byte("create:"+s3path)),
		Type:        entity.JobTypeCreateMeme,
		MediaType:   mediaTypeOf(mime),
		AccountId:   p.AccountId,
		UserId:      &p.UserId,
		InputS3Path: s3path,
		MimeType:    mime,
	}
	return s.submit(ctx, j)
}

func (s *memeJobService) SubmitUpdateMedia(ctx context.Context, p Principal, memeId, field, token string) (string, error) {
	meme, err := uuid.Parse(memeId)
	if err != nil {
		return "", fmt.Errorf("%w: meme id", ErrInvalidRequest)
	}
	f := entity.MediaField(field)
	if f != entity.MediaFieldOriginal && f != entity.MediaFieldThumbnail {
		return "", fmt.Errorf("%w: field must be original or thumbnail", ErrInvalidRequest)
	}
	s3path, mime, err := s.upload.DecodeUploadToken(token)
	if err != nil {
		return "", ErrInvalidToken
	}
	// storage-service checks the job's media type against the meme's. A
	// meme of another account is not found.
	current, err := s.proxy.GetMeme(ctx, s.accounts.Write(p), memeId)
	if err != nil {
		return "", err
	}
	j := &entity.Job{
		Id:          uuid.NewSHA1(jobIdNamespace, []byte("update:"+memeId+":"+field+":"+s3path)),
		Type:        entity.JobTypeUpdateMedia,
		MediaType:   entity.MediaType(current.Type),
		AccountId:   p.AccountId,
		UserId:      &p.UserId,
		InputS3Path: s3path,
		MimeType:    mime,
		Field:       f,
		MemeId:      &meme,
	}
	return s.submit(ctx, j)
}

func (s *memeJobService) SubmitRecompute(ctx context.Context, p Principal, memeId string) (string, error) {
	meme, err := uuid.Parse(memeId)
	if err != nil {
		return "", fmt.Errorf("%w: meme id", ErrInvalidRequest)
	}
	// storage-service checks the job's media type against the meme's. A
	// meme of another account is not found.
	current, err := s.proxy.GetMeme(ctx, s.accounts.Write(p), memeId)
	if err != nil {
		return "", err
	}
	j := &entity.Job{
		Id:        uuid.New(),
		Type:      entity.JobTypeRecompute,
		MediaType: entity.MediaType(current.Type),
		AccountId: p.AccountId,
		UserId:    &p.UserId,
		MemeId:    &meme,
	}
	return s.submit(ctx, j)
}

func (s *memeJobService) submit(ctx context.Context, j *entity.Job) (string, error) {
	stored, created, err := s.engine.Submit(ctx, j)
	if err != nil {
		return "", fmt.Errorf("submit job: %w", err)
	}
	if !created {
		s.log.InfoContext(ctx, "Job submitted again", "jobId", stored.Id, "status", stored.Status)
	}
	return stored.Id.String(), nil
}

func (s *memeJobService) GetJob(ctx context.Context, p Principal, id string) (*JobResult, error) {
	jobId, err := uuid.Parse(id)
	if err != nil {
		return nil, ErrJobNotFound
	}
	j, err := s.engine.Get(ctx, jobId)
	if errors.Is(err, job.ErrJobNotFound) {
		return nil, ErrJobNotFound
	}
	if err != nil {
		return nil, err
	}
	if j.AccountId != p.AccountId {
		return nil, ErrJobNotFound
	}
	r := &JobResult{
		Id:        j.Id.String(),
		Type:      string(j.Type),
		Status:    string(j.Status),
		Done:      j.Status == entity.JobStatusDone,
		Failed:    j.Status == entity.JobStatusFailed,
		Duplicate: j.Duplicate,
		Error:     j.Error,
	}
	if j.MemeId != nil {
		r.MemeId = j.MemeId.String()
	}
	if r.Done && r.MemeId != "" {
		meme, err := s.proxy.GetMeme(ctx, s.accounts.Read(&p), r.MemeId)
		if err != nil {
			s.log.WarnContext(ctx, "Get meme of finished job failed", "jobId", j.Id, "memeId", r.MemeId, "error", err)
		} else {
			r.Meme = meme
		}
	}
	return r, nil
}

func mediaTypeOf(mime string) entity.MediaType {
	if strings.HasPrefix(mime, "video/") {
		return entity.MediaTypeVideo
	}
	return entity.MediaTypeImage
}
