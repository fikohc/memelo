package kafka

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	commonkafka "github.com/fikohc/memelo/common/kafka"
	v1 "github.com/fikohc/memelo/gen/proto/v1"
	"github.com/fikohc/memelo/storage-service/conf"
	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/service/job"
	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.uber.org/fx"
	"google.golang.org/protobuf/proto"
)

// Backoff of a record that failed for a transient reason, e.g. the database
// being down. The record is retried until it succeeds, so its offset is never
// committed before it was stored.
const (
	minRetryBackoff = time.Second
	maxRetryBackoff = 30 * time.Second
	commitTimeout   = 10 * time.Second
)

// handler turns records into jobs (request topic) and responses (ffmpeg
// response topic).
type handler struct {
	engine         job.Engine
	publisher      job.ResultPublisher
	requestTopic   string
	ffmpegResTopic string
	log            *slog.Logger
	// backoff is the first retry delay; tests shorten it.
	backoff time.Duration
}

// handle returns an error only for transient failures worth retrying;
// malformed records are logged and dropped.
func (h *handler) handle(ctx context.Context, rec *kgo.Record) error {
	switch rec.Topic {
	case h.requestTopic:
		return h.handleRequest(ctx, rec)
	case h.ffmpegResTopic:
		return h.handleFfmpegResult(ctx, rec)
	default:
		h.log.Error("Dropping record of an unexpected topic", "topic", rec.Topic)
		return nil
	}
}

func (h *handler) handleRequest(ctx context.Context, rec *kgo.Record) error {
	var ev v1.StorageJobRequestEvent
	if err := proto.Unmarshal(rec.Value, &ev); err != nil {
		h.log.Error("Dropping undecodable request", "key", string(rec.Key), "partition", rec.Partition, "offset", rec.Offset, "error", err)
		return nil
	}
	id, nj, err := toNewJob(&ev)
	if errors.Is(err, errInvalidJobId) {
		h.log.Error("Dropping request without a valid job id", "partition", rec.Partition, "offset", rec.Offset, "error", err)
		return nil
	}
	if err != nil {
		return h.reject(ctx, id, err)
	}

	j, created, err := h.engine.Submit(ctx, nj)
	if err != nil {
		return fmt.Errorf("submit job %s: %w", id, err)
	}
	h.log.Info("Accepted job request", "jobId", id, "type", nj.Job.Type, "media", nj.Job.MediaType, "created", created, "status", j.Status)
	return nil
}

// reject answers an invalid request with a FAILED result, unless a job with
// its id exists: then the request is a broken duplicate and is ignored.
func (h *handler) reject(ctx context.Context, id uuid.UUID, reason error) error {
	_, err := h.engine.Get(ctx, id)
	if err == nil {
		h.log.Warn("Ignoring invalid request for an existing job", "jobId", id, "error", reason)
		return nil
	}
	if !errors.Is(err, job.ErrJobNotFound) {
		return fmt.Errorf("look up job %s: %w", id, err)
	}
	h.log.Warn("Rejecting invalid request", "jobId", id, "error", reason)
	rejected := &entity.Job{Id: id, Status: entity.JobStatusFailed, Error: "invalid request: " + reason.Error()}
	if err := h.publisher.Publish(ctx, rejected); err != nil {
		return fmt.Errorf("publish rejection of job %s: %w", id, err)
	}
	return nil
}

func (h *handler) handleFfmpegResult(ctx context.Context, rec *kgo.Record) error {
	var ev v1.FfmpegJobResultEvent
	if err := proto.Unmarshal(rec.Value, &ev); err != nil {
		h.log.Error("Dropping undecodable ffmpeg result", "key", string(rec.Key), "partition", rec.Partition, "offset", rec.Offset, "error", err)
		return nil
	}
	id, resp, ok, err := fromFfmpegResultEvent(&ev)
	if err != nil {
		h.log.Error("Dropping ffmpeg result without a valid job id", "partition", rec.Partition, "offset", rec.Offset, "error", err)
		return nil
	}
	if !ok {
		return nil
	}
	// The topic is shared: results of jobs other services requested are
	// unknown request ids and ignored by the engine.
	if err := h.engine.HandleResponse(ctx, id, resp); err != nil {
		return fmt.Errorf("handle ffmpeg result %s: %w", id, err)
	}
	return nil
}

// handleWithRetry handles a record until it succeeds; false means ctx ended first.
func (h *handler) handleWithRetry(ctx context.Context, rec *kgo.Record) bool {
	backoff := h.backoff
	for {
		err := h.handle(ctx, rec)
		if err == nil {
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		h.log.Error("Handle record failed, retrying", "topic", rec.Topic, "partition", rec.Partition, "offset", rec.Offset, "backoff", backoff, "error", err)
		select {
		case <-ctx.Done():
			return false
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, maxRetryBackoff)
	}
}

// handleBatch handles records in order and returns the ones handled, a prefix
// of records: it stops at the first one interrupted by ctx, so no offset past
// an unhandled record is committed.
func (h *handler) handleBatch(ctx context.Context, records []*kgo.Record) []*kgo.Record {
	for i, rec := range records {
		if !h.handleWithRetry(ctx, rec) {
			return records[:i]
		}
	}
	return records
}

// StartConsumer consumes the job request topic and ffmpeg-service's response
// topic while the app runs. Offsets are committed
// only after the records were stored; job ids and request ids dedupe
// redeliveries. Registered after the job scheduler, it stops first.
func StartConsumer(lc fx.Lifecycle, cfg *conf.Config, engine job.Engine, publisher job.ResultPublisher) error {
	log := slog.With("service", "KafkaConsumer")

	topics := []string{cfg.Kafka.RequestTopic, cfg.Kafka.FfmpegResponseTopic}
	cl, err := commonkafka.NewClient(&cfg.Kafka.Config,
		kgo.ConsumerGroup(cfg.Kafka.GroupId),
		kgo.ConsumeTopics(topics...),
		kgo.DisableAutoCommit(),
		// Partitions are not revoked while a polled batch is handled.
		kgo.BlockRebalanceOnPoll(),
	)
	if err != nil {
		return err
	}

	h := &handler{
		engine:         engine,
		publisher:      publisher,
		requestTopic:   cfg.Kafka.RequestTopic,
		ffmpegResTopic: cfg.Kafka.FfmpegResponseTopic,
		log:            log,
		backoff:        minRetryBackoff,
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	lc.Append(fx.Hook{
		OnStart: func(context.Context) error {
			go func() {
				defer close(done)
				consume(ctx, cl, h)
			}()
			log.Info("Consuming", "topics", topics, "group", cfg.Kafka.GroupId)
			return nil
		},
		OnStop: func(stopCtx context.Context) error {
			cancel()
			select {
			case <-done:
			case <-stopCtx.Done():
				log.Warn("Consumer did not stop before shutdown timeout")
			}
			cl.Close()
			return nil
		},
	})
	return nil
}

func consume(ctx context.Context, cl *kgo.Client, h *handler) {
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
				// The records are redelivered and deduplicated.
				h.log.Error("Commit offsets failed", "error", err)
			}
			commitCancel()
		}
		cl.AllowRebalance()
	}
}
