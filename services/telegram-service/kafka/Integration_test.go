package kafka

import (
	"context"
	"os"
	"testing"
	"time"

	commonkafka "github.com/fikohc/memelo/common/kafka"
	v1 "github.com/fikohc/memelo/gen/proto/v1"
	"github.com/fikohc/memelo/telegram-service/conf"
	"github.com/fikohc/memelo/telegram-service/entity"
	"github.com/fikohc/memelo/telegram-service/service/job"
	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.uber.org/fx/fxtest"
	"google.golang.org/protobuf/proto"
)

// syncEngine hands responses from the consumer goroutine to the test.
type syncEngine struct {
	job.Engine
	responses chan *entity.JobResponse
}

func (e *syncEngine) HandleResponse(_ context.Context, _ uuid.UUID, resp *entity.JobResponse) error {
	e.responses <- resp
	return nil
}

// TestKafka_RoundTrip runs the producer, the sender and the consumer against a
// real broker, e.g. the one of docker-compose:
//
//	docker compose up -d kafka
//	KAFKA_IT_BROKERS=localhost:9094 go test ./kafka -run RoundTrip
func TestKafka_RoundTrip(t *testing.T) {
	brokers := os.Getenv("KAFKA_IT_BROKERS")
	if brokers == "" {
		t.Skip("KAFKA_IT_BROKERS is not set")
	}
	suffix := "." + uuid.NewString()[:8]
	cfg := &conf.Config{Kafka: &conf.KafkaConfig{
		Config:               commonkafka.Config{Brokers: brokers},
		GroupId:              "telegram-it" + suffix,
		StorageRequestTopic:  "storage.job.request" + suffix,
		StorageResponseTopic: "storage.job.response" + suffix,
		YoutubeRequestTopic:  "youtube.download.request" + suffix,
		YoutubeResponseTopic: "youtube.download.response" + suffix,
	}}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	lc := fxtest.NewLifecycle(t)
	producer, err := NewProducer(lc, cfg)
	if err != nil {
		t.Fatalf("producer: %v", err)
	}
	engine := &syncEngine{responses: make(chan *entity.JobResponse, 2)}
	if err := StartConsumer(lc, cfg, engine); err != nil {
		t.Fatalf("consumer: %v", err)
	}
	lc.RequireStart()
	defer lc.RequireStop()

	// A stand-in for storage-service and youtube-service.
	peer, err := commonkafka.NewClient(&cfg.Kafka.Config,
		kgo.ConsumeTopics(cfg.Kafka.StorageRequestTopic, cfg.Kafka.YoutubeRequestTopic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
	)
	if err != nil {
		t.Fatalf("peer: %v", err)
	}
	defer peer.Close()

	sender := NewRequestSender(cfg, producer)
	ytReq, stReq := uuid.New(), uuid.New()
	j := &entity.Job{Id: uuid.New(), AccountId: uuid.New(), MediaType: entity.ResultTypeVideo, YoutubeUrl: "https://youtu.be/x"}
	j.RequestId, j.RequestKind = &ytReq, entity.RequestKindYoutube
	if err := sender.Send(ctx, j); err != nil {
		t.Fatalf("send youtube request: %v", err)
	}
	j.RequestId, j.RequestKind, j.InputS3Path = &stReq, entity.RequestKindStorage, "yt/x.mp4"
	if err := sender.Send(ctx, j); err != nil {
		t.Fatalf("send storage request: %v", err)
	}

	got := map[string]*kgo.Record{}
	for len(got) < 2 {
		fetches := peer.PollFetches(ctx)
		if err := ctx.Err(); err != nil {
			t.Fatalf("requests not received: %v", err)
		}
		fetches.EachRecord(func(r *kgo.Record) { got[r.Topic] = r })
	}
	var yt v1.DownloadVideoRequestEvent
	if r := got[cfg.Kafka.YoutubeRequestTopic]; string(r.Key) != ytReq.String() || proto.Unmarshal(r.Value, &yt) != nil || yt.GetYoutubeUrl() != "https://youtu.be/x" {
		t.Fatalf("youtube request = key %s %v", r.Key, &yt)
	}
	var st v1.StorageJobRequestEvent
	if r := got[cfg.Kafka.StorageRequestTopic]; string(r.Key) != stReq.String() || proto.Unmarshal(r.Value, &st) != nil || st.GetCreateMeme().GetInputS3Path() != "yt/x.mp4" {
		t.Fatalf("storage request = key %s %v", r.Key, &st)
	}

	// The services answer.
	memeId := uuid.NewString()
	path, mime := "yt/x.mp4", "video/mp4"
	results := []struct {
		topic string
		msg   proto.Message
	}{
		{cfg.Kafka.YoutubeResponseTopic, &v1.DownloadVideoResultEvent{JobId: ytReq.String(), State: v1.DownloadJobState_JOB_STATE_DONE, S3Path: &path, MimeType: &mime}},
		{cfg.Kafka.StorageResponseTopic, &v1.StorageJobResultEvent{JobId: stReq.String(), State: v1.StorageJobState_STORAGE_JOB_STATE_DONE, MemeId: &memeId}},
	}
	for _, r := range results {
		if err := commonkafka.Produce(ctx, peer, r.topic, "", r.msg); err != nil {
			t.Fatalf("produce result: %v", err)
		}
	}
	seen := map[entity.ResponseState]*entity.JobResponse{}
	for len(seen) < 2 {
		select {
		case resp := <-engine.responses:
			if resp.MemeId != nil {
				seen["storage"] = resp
			} else {
				seen["youtube"] = resp
			}
		case <-ctx.Done():
			t.Fatalf("results not consumed: got %d", len(seen))
		}
	}
	if seen["youtube"].S3Path != path || seen["storage"].MemeId.String() != memeId {
		t.Fatalf("responses = %+v", seen)
	}
}
