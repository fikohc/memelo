package service

import (
	"context"
	"errors"

	"github.com/fikohc/memelo/youtube-service/entity"
)

// ErrPublishingDisabled is returned by the publisher used when Kafka is off.
var ErrPublishingDisabled = errors.New("result publishing is disabled")

// JobResultPublisher publishes the result of a finished job submitted via
// Kafka. A job may be published more than once; receivers dedupe by job id.
type JobResultPublisher interface {
	Publish(ctx context.Context, job *entity.DownloadJob) error
}

type noopResultPublisher struct{}

func (noopResultPublisher) Publish(context.Context, *entity.DownloadJob) error {
	return ErrPublishingDisabled
}

// NewNoopResultPublisher returns a publisher that publishes nothing, so the
// results of jobs submitted via Kafka stay pending until publishing is on.
func NewNoopResultPublisher() JobResultPublisher {
	return noopResultPublisher{}
}
