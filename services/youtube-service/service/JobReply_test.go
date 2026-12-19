package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/fikohc/memelo/common/temp"
	"github.com/fikohc/memelo/youtube-service/entity"
	"github.com/google/uuid"
)

// replyStorage adds the Kafka submit and reply methods to fakeJobStorage.
type replyStorage struct {
	*fakeJobStorage
	// job is what CreatePendingIdempotent and Get return.
	job     *entity.DownloadJob
	created bool

	replyMu    sync.Mutex
	claims     int
	requested  []uuid.UUID
	markedSent []uuid.UUID
}

func (f *replyStorage) CreatePendingIdempotent(context.Context, uuid.UUID, string, int64) (*entity.DownloadJob, bool, error) {
	return f.job, f.created, nil
}

func (f *replyStorage) Get(context.Context, uuid.UUID) (*entity.DownloadJob, error) {
	return f.job, nil
}

func (f *replyStorage) ClaimCreated(context.Context, string, time.Duration, int) ([]entity.DownloadJob, error) {
	f.replyMu.Lock()
	defer f.replyMu.Unlock()
	f.claims++
	return nil, nil
}

func (f *replyStorage) RequestReply(_ context.Context, id uuid.UUID) (bool, error) {
	f.replyMu.Lock()
	defer f.replyMu.Unlock()
	f.requested = append(f.requested, id)
	return true, nil
}

func (f *replyStorage) ClaimPendingReplies(context.Context, string, time.Duration, int) ([]entity.DownloadJob, error) {
	return []entity.DownloadJob{*f.job}, nil
}

func (f *replyStorage) MarkReplySent(_ context.Context, id uuid.UUID, _ string) (bool, error) {
	f.replyMu.Lock()
	defer f.replyMu.Unlock()
	f.markedSent = append(f.markedSent, id)
	return true, nil
}

type recordingPublisher struct {
	err       error
	mu        sync.Mutex
	published []*entity.DownloadJob
}

func (p *recordingPublisher) Publish(_ context.Context, job *entity.DownloadJob) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.published = append(p.published, job)
	return p.err
}

// uploadedData is a finished upload; only GetS3Path and Close are used.
type uploadedData struct {
	temp.S3BackedData
}

func (uploadedData) GetS3Path(context.Context) (string, error) { return "video.mp4", nil }
func (uploadedData) Close() error                              { return nil }

// completingDownloader finishes every download at once.
type completingDownloader struct{}

func (completingDownloader) Download(context.Context, string, DownloadCallback[temp.S3BackedData]) (temp.S3BackedData, error) {
	return uploadedData{}, nil
}

func newReplyTestService(storage *replyStorage, publisher *recordingPublisher) *videoJobServiceImpl {
	svc := newTestJobService(storage.fakeJobStorage, time.Hour, time.Hour)
	svc.jobStorage = storage
	svc.publisher = publisher
	return svc
}

func TestSubmitIdempotent_NewJob_StartsIt(t *testing.T) {
	job := testJob()
	storage := &replyStorage{fakeJobStorage: &fakeJobStorage{leaseHeld: true}, job: job, created: true}
	publisher := &recordingPublisher{}
	svc := newReplyTestService(storage, publisher)

	created, err := svc.SubmitIdempotent(context.Background(), job.Id, entity.DownloadRequest{YoutubeURL: job.Url})
	if err != nil {
		t.Fatalf("submit: %v", err)
	}

	if !created || storage.claims != 1 || len(publisher.published) != 0 {
		t.Fatalf("created = %v, claims = %d, published = %d, want a new job claimed and nothing published",
			created, storage.claims, len(publisher.published))
	}
}

func TestSubmitIdempotent_UnfinishedDuplicate_DoesNothing(t *testing.T) {
	job := testJob()
	job.Reply = true
	storage := &replyStorage{fakeJobStorage: &fakeJobStorage{leaseHeld: true}, job: job}
	publisher := &recordingPublisher{}
	svc := newReplyTestService(storage, publisher)

	created, err := svc.SubmitIdempotent(context.Background(), job.Id, entity.DownloadRequest{YoutubeURL: job.Url})
	if err != nil {
		t.Fatalf("submit: %v", err)
	}

	if created || storage.claims != 0 || len(storage.requested) != 0 || len(publisher.published) != 0 {
		t.Fatalf("created = %v, claims = %d, reply requests = %v, published = %d, want nothing done",
			created, storage.claims, storage.requested, len(publisher.published))
	}
}

func TestSubmitIdempotent_FinishedDuplicate_PublishesResultAgain(t *testing.T) {
	job := testJob()
	job.Status = entity.JobStatusCompleted
	job.Reply = true
	storage := &replyStorage{fakeJobStorage: &fakeJobStorage{leaseHeld: true}, job: job}
	publisher := &recordingPublisher{}
	svc := newReplyTestService(storage, publisher)

	created, err := svc.SubmitIdempotent(context.Background(), job.Id, entity.DownloadRequest{YoutubeURL: job.Url})
	if err != nil {
		t.Fatalf("submit: %v", err)
	}

	if created || len(storage.requested) != 1 || len(publisher.published) != 1 || len(storage.markedSent) != 1 {
		t.Fatalf("created = %v, reply requests = %v, published = %d, marked sent = %v, want the result published again",
			created, storage.requested, len(publisher.published), storage.markedSent)
	}
}

func TestRunJob_ReplyJob_PublishesResult(t *testing.T) {
	job := testJob()
	job.Reply = true
	finished := *job
	finished.Status = entity.JobStatusCompleted
	storage := &replyStorage{fakeJobStorage: &fakeJobStorage{leaseHeld: true}, job: &finished}
	publisher := &recordingPublisher{}
	svc := newReplyTestService(storage, publisher)
	svc.downloader = completingDownloader{}

	svc.runJob(job)

	if storage.completed != 1 || len(publisher.published) != 1 || len(storage.markedSent) != 1 {
		t.Fatalf("completed = %d, published = %d, marked sent = %v, want the result published once",
			storage.completed, len(publisher.published), storage.markedSent)
	}
}

func TestRunJob_HttpJob_PublishesNothing(t *testing.T) {
	job := testJob()
	storage := &replyStorage{fakeJobStorage: &fakeJobStorage{leaseHeld: true}, job: job}
	publisher := &recordingPublisher{}
	svc := newReplyTestService(storage, publisher)
	svc.downloader = completingDownloader{}

	svc.runJob(job)

	if storage.completed != 1 || len(publisher.published) != 0 {
		t.Fatalf("completed = %d, published = %d, want a completed job and nothing published", storage.completed, len(publisher.published))
	}
}

func TestPublishPendingReplies_PublishFails_LeavesReplyPending(t *testing.T) {
	job := testJob()
	job.Status = entity.JobStatusFailed
	job.Reply = true
	storage := &replyStorage{fakeJobStorage: &fakeJobStorage{leaseHeld: true}, job: job}
	publisher := &recordingPublisher{err: errors.New("kafka down")}
	svc := newReplyTestService(storage, publisher)

	sent, err := svc.PublishPendingReplies(context.Background())
	if err != nil {
		t.Fatalf("publish pending: %v", err)
	}

	if sent != 0 || len(publisher.published) != 1 || len(storage.markedSent) != 0 {
		t.Fatalf("sent = %d, published = %d, marked sent = %v, want the reply left pending",
			sent, len(publisher.published), storage.markedSent)
	}
}
