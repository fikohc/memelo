package kafka

import (
	"context"
	"fmt"

	"github.com/fikohc/memelo/telegram-service/conf"
	"github.com/fikohc/memelo/telegram-service/entity"
	"github.com/fikohc/memelo/telegram-service/service/job"
	"google.golang.org/protobuf/proto"
)

type requestSender struct {
	producer     *Producer
	storageTopic string
	youtubeTopic string
}

// NewRequestSender produces a job's request to storage-service or
// youtube-service, keyed by request id: the other service uses it as its job
// id, so a re-sent request runs once. Responses arrive through the consumer.
func NewRequestSender(cfg *conf.Config, producer *Producer) job.RequestSender {
	return &requestSender{
		producer:     producer,
		storageTopic: cfg.Kafka.StorageRequestTopic,
		youtubeTopic: cfg.Kafka.YoutubeRequestTopic,
	}
}

func (s *requestSender) Send(ctx context.Context, j *entity.Job) error {
	var (
		topic string
		ev    proto.Message
		err   error
	)
	switch j.RequestKind {
	case entity.RequestKindStorage:
		topic = s.storageTopic
		ev, err = toStorageRequest(j)
	case entity.RequestKindYoutube:
		topic = s.youtubeTopic
		ev, err = toYoutubeRequest(j)
	default:
		return fmt.Errorf("unknown request kind %q", j.RequestKind)
	}
	if err != nil {
		return fmt.Errorf("build %s request of job %s: %w", j.RequestKind, j.Id, err)
	}
	return s.producer.produce(ctx, topic, j.RequestId.String(), ev)
}
