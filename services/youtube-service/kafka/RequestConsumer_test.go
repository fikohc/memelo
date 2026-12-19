package kafka

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	v1 "github.com/fikohc/memelo/gen/proto/v1"
	"github.com/fikohc/memelo/youtube-service/entity"
	"github.com/fikohc/memelo/youtube-service/service"
	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"
)

// fakeJobService records submits; submitErrs fail the first submits.
type fakeJobService struct {
	service.VideoJobService
	submitErrs []error
	existing   map[uuid.UUID]bool

	mu        sync.Mutex
	submitted map[uuid.UUID]entity.DownloadRequest
	calls     int
}

func (f *fakeJobService) Submit(_ context.Context, id uuid.UUID, req entity.DownloadRequest) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if len(f.submitErrs) > 0 {
		err := f.submitErrs[0]
		f.submitErrs = f.submitErrs[1:]
		return false, err
	}
	if f.submitted == nil {
		f.submitted = map[uuid.UUID]entity.DownloadRequest{}
	}
	_, seen := f.submitted[id]
	f.submitted[id] = req
	return !seen, nil
}

func (f *fakeJobService) GetJob(_ context.Context, id uuid.UUID) (*entity.DownloadJob, error) {
	if f.existing[id] {
		return &entity.DownloadJob{Id: id}, nil
	}
	return nil, service.ErrJobNotFound
}

type fakePublisher struct {
	published []*entity.DownloadJob
}

func (p *fakePublisher) Publish(_ context.Context, job *entity.DownloadJob) error {
	p.published = append(p.published, job)
	return nil
}

func newHandler(jobs *fakeJobService, pub *fakePublisher) *requestHandler {
	return &requestHandler{jobService: jobs, publisher: pub, log: slog.Default(), backoff: time.Millisecond}
}

func record(t *testing.T, ev *v1.DownloadVideoRequestEvent) *kgo.Record {
	t.Helper()
	value, err := proto.Marshal(ev)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return &kgo.Record{Key: []byte(ev.JobId), Value: value}
}

func downloadRequest(jobId string) *v1.DownloadVideoRequestEvent {
	return &v1.DownloadVideoRequestEvent{JobId: jobId, YoutubeUrl: "https://youtu.be/x", RetentionSeconds: 60}
}

func TestHandle_ValidRequest_SubmitsJob(t *testing.T) {
	jobs, pub := &fakeJobService{}, &fakePublisher{}
	id := uuid.New()

	if err := newHandler(jobs, pub).handle(context.Background(), record(t, downloadRequest(id.String()))); err != nil {
		t.Fatalf("handle: %v", err)
	}

	want := entity.DownloadRequest{YoutubeURL: "https://youtu.be/x", RetentionSeconds: 60}
	if got := jobs.submitted[id]; got != want || len(pub.published) != 0 {
		t.Fatalf("submitted = %+v, published = %d, want %+v and nothing published", got, len(pub.published), want)
	}
}

func TestHandle_DuplicateRequest_SubmitsSameJobId(t *testing.T) {
	jobs, pub := &fakeJobService{}, &fakePublisher{}
	h := newHandler(jobs, pub)
	rec := record(t, downloadRequest(uuid.NewString()))

	for range 2 {
		if err := h.handle(context.Background(), rec); err != nil {
			t.Fatalf("handle: %v", err)
		}
	}

	if jobs.calls != 2 || len(jobs.submitted) != 1 {
		t.Fatalf("calls = %d, distinct jobs = %d, want both submits keyed by the one job id", jobs.calls, len(jobs.submitted))
	}
}

func TestHandle_InvalidJobId_Dropped(t *testing.T) {
	jobs, pub := &fakeJobService{}, &fakePublisher{}

	if err := newHandler(jobs, pub).handle(context.Background(), record(t, downloadRequest("not-a-uuid"))); err != nil {
		t.Fatalf("handle: %v", err)
	}

	if jobs.calls != 0 || len(pub.published) != 0 {
		t.Fatalf("calls = %d, published = %d, want the request dropped", jobs.calls, len(pub.published))
	}
}

func TestHandle_MissingUrl_PublishesFailedResult(t *testing.T) {
	jobs, pub := &fakeJobService{}, &fakePublisher{}
	id := uuid.New()

	if err := newHandler(jobs, pub).handle(context.Background(), record(t, &v1.DownloadVideoRequestEvent{JobId: id.String()})); err != nil {
		t.Fatalf("handle: %v", err)
	}

	if jobs.calls != 0 || len(pub.published) != 1 || pub.published[0].Id != id ||
		toResultEvent(pub.published[0]).State != v1.DownloadJobState_JOB_STATE_FAILED {
		t.Fatalf("calls = %d, published = %+v, want one FAILED result for %s", jobs.calls, pub.published, id)
	}
}

func TestHandle_InvalidBodyForExistingJob_Ignored(t *testing.T) {
	id := uuid.New()
	jobs, pub := &fakeJobService{existing: map[uuid.UUID]bool{id: true}}, &fakePublisher{}

	if err := newHandler(jobs, pub).handle(context.Background(), record(t, &v1.DownloadVideoRequestEvent{JobId: id.String()})); err != nil {
		t.Fatalf("handle: %v", err)
	}

	if len(pub.published) != 0 {
		t.Fatalf("published = %d, want no rejection for an existing job", len(pub.published))
	}
}

func TestHandleBatch_TransientError_RetriedUntilSubmitted(t *testing.T) {
	jobs := &fakeJobService{submitErrs: []error{errors.New("db down"), errors.New("db down")}}
	h := newHandler(jobs, &fakePublisher{})

	handled := h.handleBatch(context.Background(), []*kgo.Record{record(t, downloadRequest(uuid.NewString()))})

	if len(handled) != 1 || jobs.calls != 3 || len(jobs.submitted) != 1 {
		t.Fatalf("handled = %d, calls = %d, submitted = %d, want one record handled after two retries", len(handled), jobs.calls, len(jobs.submitted))
	}
}

func TestHandleBatch_Stopped_DoesNotReportUnhandledRecords(t *testing.T) {
	jobs := &fakeJobService{submitErrs: []error{errors.New("db down"), errors.New("db down"), errors.New("db down")}}
	h := newHandler(jobs, &fakePublisher{})
	h.backoff = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)

	handled := h.handleBatch(ctx, []*kgo.Record{
		record(t, downloadRequest(uuid.NewString())),
		record(t, downloadRequest(uuid.NewString())),
	})

	if len(handled) != 0 {
		t.Fatalf("handled = %d, want none, so no offset is committed", len(handled))
	}
}

func TestToResultEvent_CompletedJob(t *testing.T) {
	job := &entity.DownloadJob{Id: uuid.New(), Status: entity.JobStatusCompleted, S3Path: "v.mp4", MimeType: "video/mp4"}

	ev := toResultEvent(job)

	if ev.JobId != job.Id.String() || ev.State != v1.DownloadJobState_JOB_STATE_DONE ||
		ev.GetS3Path() != "v.mp4" || ev.GetMimeType() != "video/mp4" || ev.Error != nil {
		t.Fatalf("event = %v, want a DONE event with the s3 path", ev)
	}
}

func TestToResultState_CleanedJob(t *testing.T) {
	cases := []struct {
		status entity.JobStatus
		want   v1.DownloadJobState
	}{
		// The download is gone.
		{entity.JobStatusCompleted, v1.DownloadJobState_JOB_STATE_CLEANED},
		// Expired before it ran.
		{entity.JobStatusCreated, v1.DownloadJobState_JOB_STATE_CLEANED},
		// A failed job keeps its error.
		{entity.JobStatusFailed, v1.DownloadJobState_JOB_STATE_FAILED},
	}
	for _, c := range cases {
		job := &entity.DownloadJob{Status: c.status, Cleaned: true}
		if got := toResultEvent(job).State; got != c.want {
			t.Errorf("cleaned %s job: state = %v, want %v", c.status, got, c.want)
		}
	}
}
