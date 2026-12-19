package kafka

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	v1 "github.com/fikohc/memelo/gen/proto/v1"
	"github.com/fikohc/memelo/telegram-service/entity"
	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"
)

const (
	storageTopic = "storage.job.response"
	youtubeTopic = "youtube.download.response"
)

type fakeEngine struct {
	mu        sync.Mutex
	responses map[uuid.UUID]*entity.JobResponse
	failures  int
}

func (e *fakeEngine) Submit(context.Context, *entity.Job) (*entity.Job, bool, error) {
	return nil, false, errors.New("not used")
}
func (e *fakeEngine) Get(context.Context, uuid.UUID) (*entity.Job, error) {
	return nil, errors.New("not used")
}
func (e *fakeEngine) HandleResponse(_ context.Context, id uuid.UUID, resp *entity.JobResponse) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.failures > 0 {
		e.failures--
		return errors.New("database down")
	}
	if e.responses == nil {
		e.responses = map[uuid.UUID]*entity.JobResponse{}
	}
	e.responses[id] = resp
	return nil
}
func (e *fakeEngine) Tick(context.Context)           {}
func (e *fakeEngine) Shutdown(context.Context) error { return nil }

func newHandler(e *fakeEngine) *handler {
	return &handler{engine: e, storageTopic: storageTopic, youtubeTopic: youtubeTopic, log: slog.Default(), backoff: time.Millisecond}
}

func record(t *testing.T, topic string, msg proto.Message) *kgo.Record {
	t.Helper()
	value, err := proto.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	return &kgo.Record{Topic: topic, Value: value}
}

func ptr(s string) *string { return &s }

func TestHandle_StorageResults(t *testing.T) {
	e := &fakeEngine{}
	h := newHandler(e)
	done, dup, failed, memeId := uuid.New(), uuid.New(), uuid.New(), uuid.New()

	for _, ev := range []*v1.StorageJobResultEvent{
		{JobId: done.String(), State: v1.StorageJobState_STORAGE_JOB_STATE_DONE, MemeId: ptr(memeId.String())},
		{JobId: dup.String(), State: v1.StorageJobState_STORAGE_JOB_STATE_DUPLICATE, MemeId: ptr(memeId.String())},
		{JobId: failed.String(), State: v1.StorageJobState_STORAGE_JOB_STATE_FAILED, Error: ptr("bad media")},
	} {
		if err := h.handle(context.Background(), record(t, storageTopic, ev)); err != nil {
			t.Fatalf("handle: %v", err)
		}
	}
	if r := e.responses[done]; r == nil || r.State != entity.ResponseStateDone || r.MemeId == nil || *r.MemeId != memeId {
		t.Errorf("done = %+v", r)
	}
	if r := e.responses[dup]; r == nil || r.State != entity.ResponseStateDuplicate || r.MemeId == nil {
		t.Errorf("duplicate = %+v", r)
	}
	if r := e.responses[failed]; r == nil || r.State != entity.ResponseStateFailed || r.Error != "bad media" || r.MemeId != nil {
		t.Errorf("failed = %+v", r)
	}
}

func TestHandle_YoutubeResults_NonFinalIgnored(t *testing.T) {
	e := &fakeEngine{}
	h := newHandler(e)
	done, cleaned, running := uuid.New(), uuid.New(), uuid.New()

	for _, ev := range []*v1.DownloadVideoResultEvent{
		{JobId: done.String(), State: v1.DownloadJobState_JOB_STATE_DONE, S3Path: ptr("yt/v.mp4"), MimeType: ptr("video/mp4")},
		{JobId: cleaned.String(), State: v1.DownloadJobState_JOB_STATE_CLEANED},
		{JobId: running.String(), State: v1.DownloadJobState_JOB_STATE_RUNNING},
	} {
		if err := h.handle(context.Background(), record(t, youtubeTopic, ev)); err != nil {
			t.Fatalf("handle: %v", err)
		}
	}
	if r := e.responses[done]; r == nil || r.State != entity.ResponseStateDone || r.S3Path != "yt/v.mp4" || r.MimeType != "video/mp4" {
		t.Errorf("done = %+v", r)
	}
	if r := e.responses[cleaned]; r == nil || r.State != entity.ResponseStateCleaned {
		t.Errorf("cleaned = %+v", r)
	}
	if _, ok := e.responses[running]; ok {
		t.Error("a non-final state must not reach the engine")
	}
}

func TestHandle_InvalidRecords_Dropped(t *testing.T) {
	e := &fakeEngine{}
	h := newHandler(e)
	records := []*kgo.Record{
		{Topic: storageTopic, Value: []byte{0xff, 0xff}},
		record(t, storageTopic, &v1.StorageJobResultEvent{JobId: "not-a-uuid", State: v1.StorageJobState_STORAGE_JOB_STATE_DONE}),
		record(t, storageTopic, &v1.StorageJobResultEvent{JobId: uuid.NewString(), State: v1.StorageJobState_STORAGE_JOB_STATE_DONE, MemeId: ptr("x")}),
		record(t, youtubeTopic, &v1.DownloadVideoResultEvent{JobId: "", State: v1.DownloadJobState_JOB_STATE_DONE}),
		record(t, "other.topic", &v1.StorageJobResultEvent{JobId: uuid.NewString()}),
	}
	for _, rec := range records {
		if err := h.handle(context.Background(), rec); err != nil {
			t.Fatalf("an invalid record must be dropped, not retried: %v", err)
		}
	}
	if len(e.responses) != 0 {
		t.Fatalf("nothing must reach the engine, got %d", len(e.responses))
	}
}

func TestHandleBatch_TransientError_RetriedUntilHandled(t *testing.T) {
	e := &fakeEngine{failures: 2}
	h := newHandler(e)
	id := uuid.New()
	rec := record(t, storageTopic, &v1.StorageJobResultEvent{JobId: id.String(), State: v1.StorageJobState_STORAGE_JOB_STATE_FAILED})

	handled := h.handleBatch(context.Background(), []*kgo.Record{rec})
	if len(handled) != 1 || e.responses[id] == nil {
		t.Fatalf("handled = %d, response = %v; want the record handled after retries", len(handled), e.responses[id])
	}
}

func TestHandleBatch_Stopped_DoesNotReportUnhandledRecords(t *testing.T) {
	e := &fakeEngine{failures: 1 << 30}
	h := newHandler(e)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	first := record(t, storageTopic, &v1.StorageJobResultEvent{JobId: uuid.NewString(), State: v1.StorageJobState_STORAGE_JOB_STATE_DONE})

	if handled := h.handleBatch(ctx, []*kgo.Record{first, first}); len(handled) != 0 {
		t.Fatalf("handled = %d, want none: no offset may be committed past an unhandled record", len(handled))
	}
}

func TestRequests_KeyedByRequestId(t *testing.T) {
	reqId, account := uuid.New(), uuid.New()
	j := &entity.Job{
		Id: uuid.New(), AccountId: account, MediaType: entity.ResultTypeVideo, InputS3Path: "telegram/x.mp4",
		YoutubeUrl: "https://youtu.be/x", RequestId: &reqId,
	}
	st, err := toStorageRequest(j)
	if err != nil {
		t.Fatal(err)
	}
	cm := st.GetCreateMeme()
	if st.GetJobId() != reqId.String() || st.GetAccountId() != account.String() || cm == nil ||
		cm.GetMediaType() != v1.MemeMediaType_MEME_MEDIA_TYPE_VIDEO || cm.GetInputS3Path() != "telegram/x.mp4" {
		t.Errorf("storage request = %v", st)
	}
	yt, err := toYoutubeRequest(j)
	if err != nil || yt.GetJobId() != reqId.String() || yt.GetYoutubeUrl() != "https://youtu.be/x" {
		t.Errorf("youtube request = %v, %v", yt, err)
	}

	j.MediaType = "gif"
	if _, err := toStorageRequest(j); err == nil {
		t.Error("an unknown media type must fail")
	}
	j.RequestId = nil
	if _, err := toYoutubeRequest(j); err == nil {
		t.Error("a job without a request must fail")
	}
}
