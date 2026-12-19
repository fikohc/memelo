package kafka

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	v1 "github.com/fikohc/memelo/gen/proto/v1"
	"github.com/fikohc/memelo/youtube-service/conf"
	"github.com/fikohc/memelo/youtube-service/entity"
	"github.com/fikohc/memelo/youtube-service/service"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.uber.org/fx"
	"google.golang.org/protobuf/proto"
)

// Backoff of a request that failed for a transient reason, e.g. the database
// or Kafka being down. The request is retried until it succeeds, so its offset
// is never committed before its job exists.
const (
	minRetryBackoff = time.Second
	maxRetryBackoff = 30 * time.Second
	commitTimeout   = 10 * time.Second
)

// requestHandler turns request events into jobs.
type requestHandler struct {
	jobService service.VideoJobService
	publisher  service.JobResultPublisher
	log        *slog.Logger
	// backoff is the first retry delay; tests shorten it.
	backoff time.Duration
}

// handle submits the job of one request event. It returns an error only for
// transient failures worth retrying; a malformed request is logged, answered
// with a FAILED result when it has a job id, and dropped.
func (h *requestHandler) handle(ctx context.Context, rec *kgo.Record) error {
	var ev v1.DownloadVideoRequestEvent
	if err := proto.Unmarshal(rec.Value, &ev); err != nil {
		h.log.Error("Dropping undecodable request", "key", string(rec.Key), "partition", rec.Partition, "offset", rec.Offset, "error", err)
		return nil
	}

	jobId, req, err := toDownloadRequest(&ev)
	if errors.Is(err, errInvalidJobId) {
		h.log.Error("Dropping request without a valid job id", "partition", rec.Partition, "offset", rec.Offset, "error", err)
		return nil
	}
	if err != nil {
		return h.reject(ctx, &ev, err)
	}

	created, err := h.jobService.SubmitIdempotent(ctx, jobId, req)
	if err != nil {
		return fmt.Errorf("submit job %s: %w", jobId, err)
	}
	h.log.Info("Accepted job request", "jobId", jobId, "url", req.YoutubeURL, "created", created)
	return nil
}

// reject answers an invalid request with a FAILED result, unless a job with
// its id exists: then the request is a broken duplicate and is ignored.
func (h *requestHandler) reject(ctx context.Context, ev *v1.DownloadVideoRequestEvent, reason error) error {
	jobId, _, _ := toDownloadRequest(ev)
	_, err := h.jobService.GetJob(ctx, jobId)
	if err == nil {
		h.log.Warn("Ignoring invalid request for an existing job", "jobId", jobId, "error", reason)
		return nil
	}
	if !errors.Is(err, service.ErrJobNotFound) {
		return fmt.Errorf("look up job %s: %w", jobId, err)
	}

	h.log.Warn("Rejecting invalid request", "jobId", jobId, "error", reason)
	rejected := &entity.DownloadJob{
		Id:     jobId,
		Status: entity.JobStatusFailed,
		Error:  "invalid request: " + reason.Error(),
		Reply:  true,
	}
	if err := h.publisher.Publish(ctx, rejected); err != nil {
		return fmt.Errorf("publish rejection of job %s: %w", jobId, err)
	}
	return nil
}

// handleWithRetry handles a record until it succeeds; false means ctx ended first.
func (h *requestHandler) handleWithRetry(ctx context.Context, rec *kgo.Record) bool {
	backoff := h.backoff
	for {
		err := h.handle(ctx, rec)
		if err == nil {
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		h.log.Error("Handle request failed, retrying", "partition", rec.Partition, "offset", rec.Offset, "backoff", backoff, "error", err)
		select {
		case <-ctx.Done():
			return false
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, maxRetryBackoff)
	}
}

// handleBatch handles records in order and returns the ones handled, a prefix
// of records: it stops at the first one interrupted by ctx, so no offset
// past an unhandled record is committed.
func (h *requestHandler) handleBatch(ctx context.Context, records []*kgo.Record) []*kgo.Record {
	for i, rec := range records {
		if !h.handleWithRetry(ctx, rec) {
			return records[:i]
		}
	}
	return records
}

// StartRequestConsumer consumes the request topic while the app runs, when
// Kafka is on. Offsets are committed only after the jobs of the records were
// stored, and a job id seen before creates no new job, so a redelivered
// request is harmless. Registered after the job scheduler, it stops first, so
// no job is submitted after the scheduler released its leases.
func StartRequestConsumer(lc fx.Lifecycle, cfg *conf.Config, jobService service.VideoJobService, publisher service.JobResultPublisher) error {
	log := slog.With("service", "KafkaRequestConsumer")
	if !enabled(cfg) {
		log.Info("Kafka is disabled, not consuming job requests")
		return nil
	}

	cl, err := newClient(cfg.Kafka,
		kgo.ConsumerGroup(cfg.Kafka.GroupId),
		kgo.ConsumeTopics(cfg.Kafka.RequestTopic),
		kgo.DisableAutoCommit(),
		// Partitions are not revoked while a polled batch is handled.
		kgo.BlockRebalanceOnPoll(),
	)
	if err != nil {
		return err
	}

	h := &requestHandler{jobService: jobService, publisher: publisher, log: log, backoff: minRetryBackoff}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	lc.Append(fx.Hook{
		OnStart: func(context.Context) error {
			go func() {
				defer close(done)
				consume(ctx, cl, h)
			}()
			log.Info("Consuming job requests", "topic", cfg.Kafka.RequestTopic, "group", cfg.Kafka.GroupId)
			return nil
		},
		OnStop: func(stopCtx context.Context) error {
			cancel()
			select {
			case <-done:
			case <-stopCtx.Done():
				log.Warn("Request consumer did not stop before shutdown timeout")
			}
			cl.Close()
			return nil
		},
	})
	return nil
}

func consume(ctx context.Context, cl *kgo.Client, h *requestHandler) {
	for {
		fetches := cl.PollFetches(ctx)
		if fetches.IsClientClosed() || ctx.Err() != nil {
			cl.AllowRebalance()
			return
		}
		fetches.EachError(func(topic string, partition int32, err error) {
			h.log.Error("Fetch failed", "topic", topic, "partition", partition, "error", err)
		})

		handled := h.handleBatch(ctx, fetches.Records())
		if len(handled) > 0 {
			// Commit even when stopping, so handled records are not redelivered.
			commitCtx, commitCancel := context.WithTimeout(context.WithoutCancel(ctx), commitTimeout)
			if err := cl.CommitRecords(commitCtx, handled...); err != nil {
				// The records are redelivered and deduplicated by job id.
				h.log.Error("Commit offsets failed", "error", err)
			}
			commitCancel()
		}
		cl.AllowRebalance()
	}
}
