package kafka

import (
	"context"

	"github.com/fikohc/memelo/storage-service/conf"
	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/service/job"
)

type ffmpegRequestSender struct {
	producer  *Producer
	topic     string
	retention int32
}

// NewFfmpegRequestSender produces job requests to ffmpeg-service's request
// topic, keyed by request id: ffmpeg-service uses it as its job id, so a
// re-sent request runs once. Responses arrive through the consumer.
func NewFfmpegRequestSender(cfg *conf.Config, producer *Producer) job.RequestSender {
	return &ffmpegRequestSender{
		producer:  producer,
		topic:     cfg.Kafka.FfmpegRequestTopic,
		retention: int32(cfg.FfmpegService.RetentionSeconds),
	}
}

func (s *ffmpegRequestSender) Send(ctx context.Context, req *entity.JobRequest) error {
	ev, err := toFfmpegRequestEvent(req, s.retention)
	if err != nil {
		return err
	}
	return s.producer.produce(ctx, s.topic, req.Id.String(), ev)
}

type resultPublisher struct {
	producer *Producer
	topic    string
}

// NewResultPublisher publishes the results of submitted jobs to the response
// topic.
func NewResultPublisher(cfg *conf.Config, producer *Producer) job.ResultPublisher {
	return &resultPublisher{producer: producer, topic: cfg.Kafka.ResponseTopic}
}

func (p *resultPublisher) Publish(ctx context.Context, j *entity.Job) error {
	return p.producer.produce(ctx, p.topic, j.Id.String(), toResultEvent(j))
}
