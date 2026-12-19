package kafka

import (
	"context"
	"os"
	"testing"
	"time"

	commonkafka "github.com/fikohc/memelo/common/kafka"
	v1 "github.com/fikohc/memelo/gen/proto/v1"
	"github.com/fikohc/memelo/storage-service/conf"
	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/service/job"
	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.uber.org/fx/fxtest"
	"google.golang.org/protobuf/proto"
)

// syncEngine is a fakeEngine safe for the consumer goroutine.
type syncEngine struct {
	submitted chan job.NewJob
	responses chan uuid.UUID
	job.Engine
}

func (e *syncEngine) Submit(_ context.Context, nj job.NewJob) (*entity.Job, bool, error) {
	e.submitted <- nj
	return &nj.Job, true, nil
}

func (e *syncEngine) HandleResponse(_ context.Context, id uuid.UUID, _ *entity.FfmpegResponse) error {
	e.responses <- id
	return nil
}

// TestKafka_RoundTrip runs the producer, sender, publisher and consumer
// against a real broker, e.g. the one of docker-compose:
//
//	docker compose up -d kafka
//	KAFKA_IT_BROKERS=localhost:9094 go test ./kafka -run RoundTrip
func TestKafka_RoundTrip(t *testing.T) {
	brokers := os.Getenv("KAFKA_IT_BROKERS")
	if brokers == "" {
		t.Skip("KAFKA_IT_BROKERS is not set")
	}
	suffix := "." + uuid.NewString()[:8]
	cfg := &conf.Config{
		Kafka: &conf.KafkaConfig{
			Config:              commonkafka.Config{Brokers: brokers},
			GroupId:             "storage-it" + suffix,
			RequestTopic:        "storage.job.request" + suffix,
			ResponseTopic:       "storage.job.response" + suffix,
			FfmpegRequestTopic:  "ffmpeg.job.request" + suffix,
			FfmpegResponseTopic: "ffmpeg.job.response" + suffix,
		},
		FfmpegService: &conf.FfmpegServiceConfig{RetentionSeconds: 3600},
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	lc := fxtest.NewLifecycle(t)
	producer, err := NewProducer(lc, cfg)
	if err != nil {
		t.Fatalf("producer: %v", err)
	}
	engine := &syncEngine{submitted: make(chan job.NewJob, 2), responses: make(chan uuid.UUID, 1)}
	publisher := NewResultPublisher(cfg, producer)
	if err := StartConsumer(lc, cfg, engine, publisher); err != nil {
		t.Fatalf("consumer: %v", err)
	}
	lc.RequireStart()
	defer lc.RequireStop()

	// A stand-in for ffmpeg-service and for a create-meme caller.
	peer, err := commonkafka.NewClient(&cfg.Kafka.Config,
		kgo.ConsumeTopics(cfg.Kafka.FfmpegRequestTopic, cfg.Kafka.ResponseTopic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
	)
	if err != nil {
		t.Fatalf("peer: %v", err)
	}
	defer peer.Close()
	peerProducer := &Producer{client: peer}

	// 1. storage → ffmpeg request, keyed and identified by the request id.
	req := &entity.JobRequest{Id: uuid.New(), Payload: entity.FfmpegRequest{Action: entity.FfmpegActionConvertToMp4, InputS3Path: "in.mov"}}
	if err := NewFfmpegRequestSender(cfg, producer).Send(ctx, req); err != nil {
		t.Fatalf("send ffmpeg request: %v", err)
	}
	rec := pollOne(ctx, t, peer, cfg.Kafka.FfmpegRequestTopic)
	var ffReq v1.FfmpegJobRequestEvent
	if err := proto.Unmarshal(rec.Value, &ffReq); err != nil || ffReq.JobId != req.Id.String() || string(rec.Key) != req.Id.String() {
		t.Fatalf("ffmpeg request = %v (key %s), err = %v, want job id %s", &ffReq, rec.Key, err, req.Id)
	}

	// 2. ffmpeg → storage result reaches the engine.
	out := "out.mp4"
	result := &v1.FfmpegJobResultEvent{JobId: ffReq.JobId, State: v1.FfmpegJobState_FFMPEG_JOB_STATE_DONE, OutputS3Path: &out}
	if err := peerProducer.produce(ctx, cfg.Kafka.FfmpegResponseTopic, ffReq.JobId, result); err != nil {
		t.Fatalf("produce ffmpeg result: %v", err)
	}
	select {
	case id := <-engine.responses:
		if id != req.Id {
			t.Fatalf("response for %s, want %s", id, req.Id)
		}
	case <-ctx.Done():
		t.Fatal("ffmpeg result did not reach the engine")
	}

	// 3. caller → storage create_meme and update_media requests are submitted.
	jobId, updateId, memeId := uuid.New(), uuid.New(), uuid.New()
	requests := []*v1.StorageJobRequestEvent{
		{JobId: jobId.String(), AccountId: uuid.NewString(), Request: &v1.StorageJobRequestEvent_CreateMeme{
			CreateMeme: &v1.CreateMeme{MediaType: v1.MemeMediaType_MEME_MEDIA_TYPE_IMAGE, InputS3Path: "in.jpg"}}},
		{JobId: updateId.String(), AccountId: uuid.NewString(), Request: &v1.StorageJobRequestEvent_UpdateMedia{
			UpdateMedia: &v1.UpdateMedia{MemeId: memeId.String(), MediaType: v1.MemeMediaType_MEME_MEDIA_TYPE_VIDEO,
				Field: v1.MemeMediaField_MEME_MEDIA_FIELD_ORIGINAL, InputS3Path: "in.mov"}}},
	}
	for _, r := range requests {
		if err := peerProducer.produce(ctx, cfg.Kafka.RequestTopic, r.JobId, r); err != nil {
			t.Fatalf("produce job request: %v", err)
		}
	}
	want := map[uuid.UUID]entity.JobType{jobId: entity.JobTypeCreateMeme, updateId: entity.JobTypeUpdateMedia}
	for range requests {
		select {
		case nj := <-engine.submitted:
			if want[nj.Job.Id] != nj.Job.Type || !nj.Job.Reply {
				t.Fatalf("submitted %+v, want one of %v with reply", nj.Job, want)
			}
			delete(want, nj.Job.Id)
		case <-ctx.Done():
			t.Fatalf("requests %v were not submitted", want)
		}
	}

	// 4. storage → caller result.
	if err := publisher.Publish(ctx, &entity.Job{Id: jobId, Status: entity.JobStatusDone, Result: entity.JobResult{MemeId: &memeId}}); err != nil {
		t.Fatalf("publish result: %v", err)
	}
	rec = pollOne(ctx, t, peer, cfg.Kafka.ResponseTopic)
	var res v1.StorageJobResultEvent
	if err := proto.Unmarshal(rec.Value, &res); err != nil || res.JobId != jobId.String() || res.GetMemeId() != memeId.String() ||
		res.State != v1.StorageJobState_STORAGE_JOB_STATE_DONE {
		t.Fatalf("result = %v, err = %v, want DONE with meme %s", &res, err, memeId)
	}
}

func pollOne(ctx context.Context, t *testing.T, cl *kgo.Client, topic string) *kgo.Record {
	t.Helper()
	for {
		fetches := cl.PollFetches(ctx)
		if ctx.Err() != nil {
			t.Fatalf("no record on %s", topic)
		}
		var found *kgo.Record
		fetches.EachRecord(func(r *kgo.Record) {
			if found == nil && r.Topic == topic {
				found = r
			}
		})
		if found != nil {
			return found
		}
	}
}
