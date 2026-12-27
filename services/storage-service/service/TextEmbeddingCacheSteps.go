package service

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/fikohc/memelo/storage-service/conf"
	"github.com/fikohc/memelo/storage-service/ocr"
	"github.com/fikohc/memelo/storage-service/service/job"
	"github.com/fikohc/memelo/storage-service/storage"
)

// NewFlushTextEmbeddingUsageStep writes the query embedding uses served from
// memory to Postgres on every scheduler tick, and once more on stop.
func NewFlushTextEmbeddingUsageStep(cache *ocr.CachedEmbeddingExtractor) job.HousekeepingStep {
	return job.HousekeepingStep{Name: "flush query embedding usage", Run: cache.FlushUsage, OnStop: true}
}

// NewEvictTextEmbeddingsStep deletes all but the most used query embeddings
// (text-embedding-cache.max-rows), at most every evict-interval-seconds per
// pod. Pods may run it at the same time: the delete gives the same result.
func NewEvictTextEmbeddingsStep(cfg *conf.Config, store *storage.TextEmbeddingStorageImpl) job.HousekeepingStep {
	maxRows := cfg.TextEmbeddingCache.MaxRowsOrDefault()
	interval := cfg.TextEmbeddingCache.EvictInterval()
	log := slog.With("service", "TextEmbeddingCache")
	var mu sync.Mutex
	var last time.Time
	return job.HousekeepingStep{
		Name: "evict query embeddings",
		Run: func(ctx context.Context) error {
			if maxRows <= 0 {
				return nil
			}
			mu.Lock()
			defer mu.Unlock()
			if !last.IsZero() && time.Since(last) < interval {
				return nil
			}
			n, err := store.Evict(ctx, maxRows)
			if err != nil {
				return err
			}
			last = time.Now()
			if n > 0 {
				log.InfoContext(ctx, "Evicted query embeddings", "count", n, "maxRows", maxRows)
			}
			return nil
		},
	}
}
