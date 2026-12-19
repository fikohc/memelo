package kafka

import (
	"context"
	"fmt"

	commonkafka "github.com/fikohc/memelo/common/kafka"
	"github.com/fikohc/memelo/youtube-service/conf"
	"github.com/fikohc/memelo/youtube-service/entity"
	"github.com/fikohc/memelo/youtube-service/service"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.uber.org/fx"
)

type resultPublisher struct {
	client *kgo.Client
	topic  string
}

// Publish sends the result event of a job to the response topic, keyed by
// job id, and waits until the brokers acknowledged it.
func (p *resultPublisher) Publish(ctx context.Context, job *entity.DownloadJob) error {
	if err := commonkafka.Produce(ctx, p.client, p.topic, job.Id.String(), toResultEvent(job)); err != nil {
		return fmt.Errorf("publish result of job %s: %w", job.Id, err)
	}
	return nil
}

// NewResultPublisher returns the publisher of job results to the response
// topic. It is created before the job service, so it is closed only after the
// jobs stopped.
func NewResultPublisher(lc fx.Lifecycle, cfg *conf.Config) (service.JobResultPublisher, error) {
	cl, err := commonkafka.NewClient(&cfg.Kafka.Config)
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
