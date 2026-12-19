package service

import (
	"context"

	"github.com/fikohc/memelo/youtube-service/entity"
)

// JobResultPublisher publishes the result of a finished job. A job may be
// published more than once; receivers dedupe by job id.
type JobResultPublisher interface {
	Publish(ctx context.Context, job *entity.DownloadJob) error
}
