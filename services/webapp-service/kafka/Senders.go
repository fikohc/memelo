package kafka

import (
	"context"
	"fmt"

	"github.com/fikohc/memelo/webapp/conf"
	"github.com/fikohc/memelo/webapp/entity"
	"github.com/fikohc/memelo/webapp/service/job"
)

type requestSender struct {
	producer     *Producer
	storageTopic string
}

// NewRequestSender produces a job's request to storage-service, keyed by
// request id: storage-service uses it as its job id, so a re-sent request
// runs once. Responses arrive through the consumer.
func NewRequestSender(cfg *conf.Config, producer *Producer) job.RequestSender {
	return &requestSender{producer: producer, storageTopic: cfg.Kafka.StorageRequestTopic}
}

func (s *requestSender) Send(ctx context.Context, j *entity.Job) error {
	if j.RequestKind != entity.RequestKindStorage {
		return fmt.Errorf("unknown request kind %q", j.RequestKind)
	}
	ev, err := toStorageRequest(j)
	if err != nil {
		return fmt.Errorf("build storage request of job %s: %w", j.Id, err)
	}
	return s.producer.produce(ctx, s.storageTopic, j.RequestId.String(), ev)
}
