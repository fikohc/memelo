package kafka

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	v1 "github.com/fikohc/memelo/gen/proto/v1"
	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/service/job"
	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"
)

const (
	reqTopic = "storage.job.request"
	resTopic = "ffmpeg.job.response"
)

// fakeEngine records submits and responses; submitErrs fail the first submits.
type fakeEngine struct {
	job.Engine
	submitErrs []error
	existing   map[uuid.UUID]bool

	mu        sync.Mutex
	submitted map[uuid.UUID]job.NewJob
	calls     int
	responses map[uuid.UUID]*entity.FfmpegResponse
}

func (f *fakeEngine) Submit(_ context.Context, nj job.NewJob) (*entity.Job, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if len(f.submitErrs) > 0 {
		err := f.submitErrs[0]
		f.submitErrs = f.submitErrs[1:]
		return nil, false, err
	}
	if f.submitted == nil {
		f.submitted = map[uuid.UUID]job.NewJob{}
	}
	_, seen := f.submitted[nj.Job.Id]
	f.submitted[nj.Job.Id] = nj
	return &nj.Job, !seen, nil
}

func (f *fakeEngine) Get(_ context.Context, id uuid.UUID) (*entity.Job, error) {
	if f.existing[id] {
		return &entity.Job{Id: id}, nil
	}
	return nil, job.ErrJobNotFound
}

func (f *fakeEngine) HandleResponse(_ context.Context, id uuid.UUID, resp *entity.FfmpegResponse) error {
	if f.responses == nil {
		f.responses = map[uuid.UUID]*entity.FfmpegResponse{}
	}
	f.responses[id] = resp
	return nil
}

type fakePublisher struct{ published []*entity.Job }

func (p *fakePublisher) Publish(_ context.Context, j *entity.Job) error {
	p.published = append(p.published, j)
	return nil
}

func newHandler(e *fakeEngine, p *fakePublisher) *handler {
	return &handler{engine: e, publisher: p, requestTopic: reqTopic, ffmpegResTopic: resTopic, log: slog.Default(), backoff: time.Millisecond}
}

func record(t *testing.T, topic string, msg proto.Message) *kgo.Record {
	t.Helper()
	value, err := proto.Marshal(msg)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return &kgo.Record{Topic: topic, Value: value}
}

func memeRequest(jobId string) *v1.StorageJobRequestEvent {
	return &v1.StorageJobRequestEvent{
		JobId:     jobId,
		AccountId: uuid.NewString(),
		Request: &v1.StorageJobRequestEvent_CreateMeme{CreateMeme: &v1.CreateMeme{
			MediaType:   v1.MemeMediaType_MEME_MEDIA_TYPE_VIDEO,
			InputS3Path: "in.mp4",
		}},
	}
}

func updateRequest(jobId string, memeId uuid.UUID, field v1.MemeMediaField) *v1.StorageJobRequestEvent {
	return &v1.StorageJobRequestEvent{
		JobId:     jobId,
		AccountId: uuid.NewString(),
		Request: &v1.StorageJobRequestEvent_UpdateMedia{UpdateMedia: &v1.UpdateMedia{
			MemeId:      memeId.String(),
			MediaType:   v1.MemeMediaType_MEME_MEDIA_TYPE_IMAGE,
			Field:       field,
			InputS3Path: "thumb.png",
		}},
	}
}

func TestHandle_ValidRequest_SubmitsReplyJob(t *testing.T) {
	e, p := &fakeEngine{}, &fakePublisher{}
	id := uuid.New()

	if err := newHandler(e, p).handle(context.Background(), record(t, reqTopic, memeRequest(id.String()))); err != nil {
		t.Fatalf("handle: %v", err)
	}

	got := e.submitted[id].Job
	if got.Type != entity.JobTypeCreateMeme || got.MediaType != entity.VideoMetadataType || !got.Reply ||
		got.Params.CreateMeme == nil || got.Params.CreateMeme.InputS3Path != "in.mp4" || got.Params.UpdateMedia != nil {
		t.Fatalf("submitted = %+v, want a create_meme video job that replies", got)
	}
	if len(p.published) != 0 {
		t.Fatal("nothing must be published")
	}
}

func TestHandle_UpdateMediaRequest_SubmitsUpdateJob(t *testing.T) {
	e, p := &fakeEngine{}, &fakePublisher{}
	id, memeId := uuid.New(), uuid.New()

	rec := record(t, reqTopic, updateRequest(id.String(), memeId, v1.MemeMediaField_MEME_MEDIA_FIELD_THUMBNAIL))
	if err := newHandler(e, p).handle(context.Background(), rec); err != nil {
		t.Fatalf("handle: %v", err)
	}

	got := e.submitted[id].Job
	u := got.Params.UpdateMedia
	if got.Type != entity.JobTypeUpdateMedia || got.MediaType != entity.ImageMetadataType || !got.Reply || got.Params.CreateMeme != nil ||
		u == nil || u.InputS3Path != "thumb.png" || u.TargetImageId != memeId || u.Field != entity.MediaFieldThumbnail {
		t.Fatalf("submitted = %+v, want an update_media thumbnail job of meme %s", got, memeId)
	}
}

func TestHandle_InvalidUpdateMedia_Rejected(t *testing.T) {
	cases := map[string]func(*v1.UpdateMedia){
		"no field": func(u *v1.UpdateMedia) { u.Field = v1.MemeMediaField_MEME_MEDIA_FIELD_UNSPECIFIED },
		"bad meme": func(u *v1.UpdateMedia) { u.MemeId = "nope" },
		"no input": func(u *v1.UpdateMedia) { u.InputS3Path = "" },
		"no media": func(u *v1.UpdateMedia) { u.MediaType = v1.MemeMediaType_MEME_MEDIA_TYPE_UNSPECIFIED },
	}
	for name, mutate := range cases {
		e, p := &fakeEngine{}, &fakePublisher{}
		ev := updateRequest(uuid.NewString(), uuid.New(), v1.MemeMediaField_MEME_MEDIA_FIELD_ORIGINAL)
		mutate(ev.GetUpdateMedia())
		if err := newHandler(e, p).handle(context.Background(), record(t, reqTopic, ev)); err != nil {
			t.Fatalf("%s: handle: %v", name, err)
		}
		if e.calls != 0 || len(p.published) != 1 {
			t.Errorf("%s: calls = %d, published = %d, want one rejection", name, e.calls, len(p.published))
		}
	}
}

func TestHandle_EmptyRequest_Rejected(t *testing.T) {
	e, p := &fakeEngine{}, &fakePublisher{}
	ev := &v1.StorageJobRequestEvent{JobId: uuid.NewString(), AccountId: uuid.NewString()}
	if err := newHandler(e, p).handle(context.Background(), record(t, reqTopic, ev)); err != nil {
		t.Fatalf("handle: %v", err)
	}
	if e.calls != 0 || len(p.published) != 1 {
		t.Fatalf("calls = %d, published = %d, want one rejection", e.calls, len(p.published))
	}
}

func TestHandle_DuplicateRequest_SubmitsSameJobId(t *testing.T) {
	e, p := &fakeEngine{}, &fakePublisher{}
	h := newHandler(e, p)
	rec := record(t, reqTopic, memeRequest(uuid.NewString()))

	for range 2 {
		if err := h.handle(context.Background(), rec); err != nil {
			t.Fatalf("handle: %v", err)
		}
	}
	if e.calls != 2 || len(e.submitted) != 1 {
		t.Fatalf("calls = %d, distinct jobs = %d, want both keyed by one job id", e.calls, len(e.submitted))
	}
}

func TestHandle_InvalidJobId_Dropped(t *testing.T) {
	e, p := &fakeEngine{}, &fakePublisher{}
	if err := newHandler(e, p).handle(context.Background(), record(t, reqTopic, memeRequest("nope"))); err != nil {
		t.Fatalf("handle: %v", err)
	}
	if e.calls != 0 || len(p.published) != 0 {
		t.Fatalf("calls = %d, published = %d, want the request dropped", e.calls, len(p.published))
	}
}

func TestHandle_InvalidBody_PublishesFailedResult(t *testing.T) {
	e, p := &fakeEngine{}, &fakePublisher{}
	id := uuid.New()
	ev := memeRequest(id.String())
	ev.GetCreateMeme().MediaType = v1.MemeMediaType_MEME_MEDIA_TYPE_UNSPECIFIED

	if err := newHandler(e, p).handle(context.Background(), record(t, reqTopic, ev)); err != nil {
		t.Fatalf("handle: %v", err)
	}
	if e.calls != 0 || len(p.published) != 1 {
		t.Fatalf("calls = %d, published = %d, want one rejection", e.calls, len(p.published))
	}
	if got := toResultEvent(p.published[0]); got.JobId != id.String() || got.State != v1.StorageJobState_STORAGE_JOB_STATE_FAILED {
		t.Fatalf("result = %v, want FAILED for %s", got, id)
	}
}

func TestHandle_InvalidBodyForExistingJob_Ignored(t *testing.T) {
	id := uuid.New()
	e, p := &fakeEngine{existing: map[uuid.UUID]bool{id: true}}, &fakePublisher{}
	ev := memeRequest(id.String())
	ev.GetCreateMeme().InputS3Path = ""

	if err := newHandler(e, p).handle(context.Background(), record(t, reqTopic, ev)); err != nil {
		t.Fatalf("handle: %v", err)
	}
	if len(p.published) != 0 {
		t.Fatalf("published = %d, want no rejection for an existing job", len(p.published))
	}
}

func TestHandle_FfmpegResult_DeliveredToEngine(t *testing.T) {
	e := &fakeEngine{}
	id := uuid.New()
	out := "slice-0.mp4"
	ev := &v1.FfmpegJobResultEvent{
		JobId:  id.String(),
		State:  v1.FfmpegJobState_FFMPEG_JOB_STATE_DONE,
		Slices: []*v1.VideoSliceResult{{S3Path: out, StartTimeSeconds: 0, EndTimeSeconds: 15}},
	}

	if err := newHandler(e, &fakePublisher{}).handle(context.Background(), record(t, resTopic, ev)); err != nil {
		t.Fatalf("handle: %v", err)
	}
	got := e.responses[id]
	if got == nil || !got.Ok() || len(got.Slices) != 1 || got.Slices[0].Path != out || got.Slices[0].EndTime != 15 {
		t.Fatalf("response = %+v, want one DONE slice", got)
	}
}

func TestHandle_FfmpegResultNotFinal_Ignored(t *testing.T) {
	e := &fakeEngine{}
	ev := &v1.FfmpegJobResultEvent{JobId: uuid.NewString(), State: v1.FfmpegJobState_FFMPEG_JOB_STATE_RUNNING}
	if err := newHandler(e, &fakePublisher{}).handle(context.Background(), record(t, resTopic, ev)); err != nil {
		t.Fatalf("handle: %v", err)
	}
	if len(e.responses) != 0 {
		t.Fatalf("responses = %v, want none", e.responses)
	}
}

func TestHandleBatch_TransientError_RetriedUntilSubmitted(t *testing.T) {
	e := &fakeEngine{submitErrs: []error{errors.New("db down"), errors.New("db down")}}
	h := newHandler(e, &fakePublisher{})
	records := []*kgo.Record{record(t, reqTopic, memeRequest(uuid.NewString()))}

	if handled := h.handleBatch(context.Background(), records); len(handled) != 1 || e.calls != 3 {
		t.Fatalf("handled = %d, calls = %d, want one record after two retries", len(handled), e.calls)
	}
}

func TestHandleBatch_Stopped_DoesNotReportUnhandledRecords(t *testing.T) {
	e := &fakeEngine{submitErrs: []error{errors.New("db down"), errors.New("db down"), errors.New("db down")}}
	h := newHandler(e, &fakePublisher{})
	h.backoff = time.Hour
	records := []*kgo.Record{record(t, reqTopic, memeRequest(uuid.NewString())), record(t, reqTopic, memeRequest(uuid.NewString()))}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)

	if handled := h.handleBatch(ctx, records); len(handled) != 0 {
		t.Fatalf("handled = %d, want none, so no offset is committed", len(handled))
	}
}

func TestToFfmpegRequestEvent_KeyedByRequestId(t *testing.T) {
	req := &entity.JobRequest{Id: uuid.New(), Payload: entity.FfmpegRequest{
		Action: entity.FfmpegActionSliceVideo, InputS3Path: "v.mp4", IntervalSeconds: 15, OverlapSeconds: 2,
	}}
	ev, err := toFfmpegRequestEvent(req, 86400)
	if err != nil {
		t.Fatalf("map: %v", err)
	}
	if ev.JobId != req.Id.String() || ev.GetSliceVideo().GetIntervalSeconds() != 15 || ev.RetentionSeconds != 86400 {
		t.Fatalf("event = %v, want the request id as ffmpeg job id", ev)
	}
}
