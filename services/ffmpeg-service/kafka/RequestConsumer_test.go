package kafka

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/fikohc/memelo/ffmpeg-service/entity"
	"github.com/fikohc/memelo/ffmpeg-service/service"
	v1 "github.com/fikohc/memelo/gen/proto/v1"
	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"
)

// fakeJobService records submits; submitErrs fail the first submits.
type fakeJobService struct {
	service.FfmpegJobService
	submitErrs []error
	existing   map[uuid.UUID]bool

	mu        sync.Mutex
	submitted map[uuid.UUID]entity.JobRequest
	calls     int
}

func (f *fakeJobService) Submit(_ context.Context, id uuid.UUID, req entity.JobRequest) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if len(f.submitErrs) > 0 {
		err := f.submitErrs[0]
		f.submitErrs = f.submitErrs[1:]
		return false, err
	}
	if f.submitted == nil {
		f.submitted = map[uuid.UUID]entity.JobRequest{}
	}
	_, seen := f.submitted[id]
	f.submitted[id] = req
	return !seen, nil
}

func (f *fakeJobService) GetJob(_ context.Context, id uuid.UUID) (*entity.FfmpegJob, error) {
	if f.existing[id] {
		return &entity.FfmpegJob{Id: id}, nil
	}
	return nil, service.ErrJobNotFound
}

type fakePublisher struct {
	published []*entity.FfmpegJob
}

func (p *fakePublisher) Publish(_ context.Context, job *entity.FfmpegJob) error {
	p.published = append(p.published, job)
	return nil
}

func newHandler(jobs *fakeJobService, pub *fakePublisher) *requestHandler {
	return &requestHandler{jobService: jobs, publisher: pub, log: slog.Default(), backoff: time.Millisecond}
}

func record(t *testing.T, ev *v1.FfmpegJobRequestEvent) *kgo.Record {
	t.Helper()
	value, err := proto.Marshal(ev)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return &kgo.Record{Key: []byte(ev.JobId), Value: value}
}

func sliceRequest(jobId string, interval, overlap int32) *v1.FfmpegJobRequestEvent {
	return &v1.FfmpegJobRequestEvent{
		JobId:       jobId,
		InputS3Path: "in.mp4",
		Action: &v1.FfmpegJobRequestEvent_SliceVideo{
			SliceVideo: &v1.SliceVideoAction{IntervalSeconds: interval, OverlapSeconds: overlap},
		},
	}
}

func TestHandle_ValidRequest_SubmitsJob(t *testing.T) {
	jobs, pub := &fakeJobService{}, &fakePublisher{}
	id := uuid.New()

	if err := newHandler(jobs, pub).handle(context.Background(), record(t, sliceRequest(id.String(), 15, 2))); err != nil {
		t.Fatalf("handle: %v", err)
	}

	want := entity.JobRequest{InputS3Path: "in.mp4", Action: entity.ActionSliceVideo, IntervalSeconds: 15, OverlapSeconds: 2}
	if got := jobs.submitted[id]; got != want || len(pub.published) != 0 {
		t.Fatalf("submitted = %+v, published = %d, want %+v and nothing published", got, len(pub.published), want)
	}
}

func TestHandle_ExtractAudioRequest_SubmitsJob(t *testing.T) {
	jobs, pub := &fakeJobService{}, &fakePublisher{}
	id := uuid.New()
	ev := &v1.FfmpegJobRequestEvent{
		JobId:       id.String(),
		InputS3Path: "in.mp4",
		Action:      &v1.FfmpegJobRequestEvent_ExtractAudio{ExtractAudio: &v1.ExtractAudioAction{}},
	}

	if err := newHandler(jobs, pub).handle(context.Background(), record(t, ev)); err != nil {
		t.Fatalf("handle: %v", err)
	}

	want := entity.JobRequest{InputS3Path: "in.mp4", Action: entity.ActionExtractAudio}
	if got := jobs.submitted[id]; got != want {
		t.Fatalf("submitted = %+v, want %+v", got, want)
	}
}

func TestHandle_DuplicateRequest_SubmitsSameJobId(t *testing.T) {
	jobs, pub := &fakeJobService{}, &fakePublisher{}
	h := newHandler(jobs, pub)
	rec := record(t, sliceRequest(uuid.NewString(), 15, 2))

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

	if err := newHandler(jobs, pub).handle(context.Background(), record(t, sliceRequest("not-a-uuid", 15, 2))); err != nil {
		t.Fatalf("handle: %v", err)
	}

	if jobs.calls != 0 || len(pub.published) != 0 {
		t.Fatalf("calls = %d, published = %d, want the request dropped", jobs.calls, len(pub.published))
	}
}

func TestHandle_Undecodable_Dropped(t *testing.T) {
	jobs, pub := &fakeJobService{}, &fakePublisher{}

	if err := newHandler(jobs, pub).handle(context.Background(), &kgo.Record{Value: []byte{0xff, 0xff, 0xff}}); err != nil {
		t.Fatalf("handle: %v", err)
	}

	if jobs.calls != 0 || len(pub.published) != 0 {
		t.Fatalf("calls = %d, published = %d, want the request dropped", jobs.calls, len(pub.published))
	}
}

func TestHandle_InvalidBody_PublishesFailedResult(t *testing.T) {
	jobs, pub := &fakeJobService{}, &fakePublisher{}
	id := uuid.New()

	if err := newHandler(jobs, pub).handle(context.Background(), record(t, sliceRequest(id.String(), 2, 15))); err != nil {
		t.Fatalf("handle: %v", err)
	}

	if jobs.calls != 0 || len(pub.published) != 1 || pub.published[0].Id != id || pub.published[0].Status != entity.JobStatusFailed {
		t.Fatalf("calls = %d, published = %+v, want one FAILED result for %s", jobs.calls, pub.published, id)
	}
	if got := toResultEvent(pub.published[0]).State; got != v1.FfmpegJobState_FFMPEG_JOB_STATE_FAILED {
		t.Fatalf("state = %v, want FAILED", got)
	}
}

func TestHandle_InvalidBodyForExistingJob_Ignored(t *testing.T) {
	id := uuid.New()
	jobs, pub := &fakeJobService{existing: map[uuid.UUID]bool{id: true}}, &fakePublisher{}

	if err := newHandler(jobs, pub).handle(context.Background(), record(t, &v1.FfmpegJobRequestEvent{JobId: id.String()})); err != nil {
		t.Fatalf("handle: %v", err)
	}

	if len(pub.published) != 0 {
		t.Fatalf("published = %d, want no rejection for an existing job", len(pub.published))
	}
}

func TestHandleBatch_TransientError_RetriedUntilSubmitted(t *testing.T) {
	jobs := &fakeJobService{submitErrs: []error{errors.New("db down"), errors.New("db down")}}
	h := newHandler(jobs, &fakePublisher{})
	records := []*kgo.Record{record(t, sliceRequest(uuid.NewString(), 15, 2))}

	handled := h.handleBatch(context.Background(), records)

	if len(handled) != 1 || jobs.calls != 3 || len(jobs.submitted) != 1 {
		t.Fatalf("handled = %d, calls = %d, submitted = %d, want one record handled after two retries", len(handled), jobs.calls, len(jobs.submitted))
	}
}

func TestHandleBatch_Stopped_DoesNotReportUnhandledRecords(t *testing.T) {
	jobs := &fakeJobService{submitErrs: []error{errors.New("db down"), errors.New("db down"), errors.New("db down")}}
	h := newHandler(jobs, &fakePublisher{})
	h.backoff = time.Hour
	records := []*kgo.Record{
		record(t, sliceRequest(uuid.NewString(), 15, 2)),
		record(t, sliceRequest(uuid.NewString(), 15, 2)),
	}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)

	handled := h.handleBatch(ctx, records)

	if len(handled) != 0 {
		t.Fatalf("handled = %d, want none, so no offset is committed", len(handled))
	}
}

func TestToResultEvent_CompletedSliceJob(t *testing.T) {
	job := &entity.FfmpegJob{
		Id:     uuid.New(),
		Status: entity.JobStatusCompleted,
		Result: entity.JobResult{Slices: []entity.SliceResult{{S3Path: "a.mp4", StartTime: 0, EndTime: 15}}},
	}

	ev := toResultEvent(job)

	if ev.JobId != job.Id.String() || ev.State != v1.FfmpegJobState_FFMPEG_JOB_STATE_DONE ||
		len(ev.Slices) != 1 || ev.Slices[0].S3Path != "a.mp4" || ev.Slices[0].EndTimeSeconds != 15 || ev.OutputS3Path != nil || ev.Error != nil {
		t.Fatalf("event = %v, want a DONE event with one slice", ev)
	}
}

func TestToResultState_CleanedJob(t *testing.T) {
	cases := []struct {
		status entity.JobStatus
		want   v1.FfmpegJobState
	}{
		// The outputs are gone.
		{entity.JobStatusCompleted, v1.FfmpegJobState_FFMPEG_JOB_STATE_CLEANED},
		// Expired before it ran.
		{entity.JobStatusCreated, v1.FfmpegJobState_FFMPEG_JOB_STATE_CLEANED},
		// A failed job keeps its error.
		{entity.JobStatusFailed, v1.FfmpegJobState_FFMPEG_JOB_STATE_FAILED},
	}
	for _, c := range cases {
		job := &entity.FfmpegJob{Status: c.status, Cleaned: true}
		if got := toResultEvent(job).State; got != c.want {
			t.Errorf("cleaned %s job: state = %v, want %v", c.status, got, c.want)
		}
	}
}

func TestHandle_ProbeRequest_SubmitsJob(t *testing.T) {
	jobs, pub := &fakeJobService{}, &fakePublisher{}
	id := uuid.New()
	ev := &v1.FfmpegJobRequestEvent{
		JobId:       id.String(),
		InputS3Path: "in.mp4",
		Action:      &v1.FfmpegJobRequestEvent_Probe{Probe: &v1.ProbeAction{}},
	}
	if err := newHandler(jobs, pub).handle(context.Background(), record(t, ev)); err != nil {
		t.Fatalf("handle: %v", err)
	}
	want := entity.JobRequest{InputS3Path: "in.mp4", Action: entity.ActionProbe}
	if got := jobs.submitted[id]; got != want {
		t.Fatalf("submitted = %+v, want %+v", got, want)
	}
}

func TestToResultEvent_CompletedProbeJob(t *testing.T) {
	job := &entity.FfmpegJob{
		Id:     uuid.New(),
		Status: entity.JobStatusCompleted,
		Result: entity.JobResult{Width: 1280, Height: 720, DurationSeconds: 3.5},
	}
	ev := toResultEvent(job)
	mi := ev.GetMediaInfo()
	if mi == nil || mi.GetWidth() != 1280 || mi.GetHeight() != 720 || mi.GetDurationSeconds() != 3.5 {
		t.Fatalf("media info = %+v, want 1280x720 3.5s", mi)
	}
	if ev.OutputS3Path != nil {
		t.Fatalf("output = %q, want none", ev.GetOutputS3Path())
	}
}
