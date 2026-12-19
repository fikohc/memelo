package kafka

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/fikohc/memelo/youtube-service/conf"
	"github.com/fikohc/memelo/youtube-service/entity"
	"github.com/fikohc/memelo/youtube-service/service"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.uber.org/fx"
	"google.golang.org/protobuf/proto"
)

type resultPublisher struct {
	client *kgo.Client
	topic  string
}

// Publish sends the result event of a job to the response topic, keyed by
// job id, and waits until the brokers acknowledged it.
func (p *resultPublisher) Publish(ctx context.Context, job *entity.DownloadJob) error {
	ev := toResultEvent(job)
	value, err := proto.Marshal(ev)
	if err != nil {
		return fmt.Errorf("kafka: marshal result event: %w", err)
	}
	jobId := job.Id.String()
	rec := &kgo.Record{
		Topic: p.topic,
		Key:   []byte(jobId),
		Value: value,
		Headers: []kgo.RecordHeader{
			{Key: headerJobId, Value: []byte(jobId)},
			{Key: headerMessageType, Value: []byte(ev.ProtoReflect().Descriptor().FullName())},
		},
	}
	if err := p.client.ProduceSync(ctx, rec).FirstErr(); err != nil {
		return fmt.Errorf("kafka: produce result event: %w", err)
	}
	return nil
}

// NewResultPublisher returns the publisher of job results to the response
// topic, or one that publishes nothing when Kafka is off. It is created before
// the job service, so it is closed only after the jobs stopped.
func NewResultPublisher(lc fx.Lifecycle, cfg *conf.Config) (service.JobResultPublisher, error) {
	if !enabled(cfg) {
		slog.Info("Kafka is disabled, job results are not published", "service", "KafkaResultPublisher")
		return service.NewNoopResultPublisher(), nil
	}

	cl, err := newClient(cfg.Kafka)
	if err != nil {
		return nil, err
	}
	lc.Append(fx.Hook{
		OnStop: func(context.Context) error {
			cl.Close()
			return nil
		},
	})
	return &resultPublisher{client: cl, topic: cfg.Kafka.ResponseTopic}, nil
}
