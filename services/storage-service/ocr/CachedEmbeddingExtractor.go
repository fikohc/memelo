package ocr

import (
	"context"
	"log/slog"
	"sync"

	"github.com/bluele/gcache"
	"github.com/fikohc/memelo/common/temp"
	"github.com/fikohc/memelo/storage-service/conf"
	"github.com/fikohc/memelo/storage-service/entity"
)

const defaultTextEmbeddingCacheSize = 512

// TextEmbeddingCache is the Postgres level of the query embedding cache
// (storage.TextEmbeddingStorageImpl).
type TextEmbeddingCache interface {
	// Get returns the cached embedding and counts the use, or nil if there is none.
	Get(ctx context.Context, text, model string, dims int) (*entity.EmbeddingItem, error)
	// Save stores the embedding under item.Model; an existing row is kept.
	Save(ctx context.Context, text string, dims int, item entity.EmbeddingItem) error
	// AddUsage adds uses by text; texts without a row are ignored.
	AddUsage(ctx context.Context, model string, dims int, counts map[string]int64) error
}

// CachedEmbeddingExtractor caches text (search query) embeddings in memory,
// then in Postgres; media embeddings are not cached. Uses served from memory
// are counted and written to Postgres by FlushUsage.
type CachedEmbeddingExtractor struct {
	inner   LlmEmbeddingExtractor
	cache   gcache.Cache
	store   TextEmbeddingCache
	model   string
	dims    int
	sLogger *slog.Logger

	mu      sync.Mutex
	pending map[string]int64
}

func NewCachedEmbeddingExtractor(inner LlmEmbeddingExtractor, store TextEmbeddingCache, cfg *conf.Config) *CachedEmbeddingExtractor {
	dims := 0
	if cfg.Extracting != nil {
		dims = cfg.Extracting.EmbeddingDimensions
	}
	return &CachedEmbeddingExtractor{
		inner:   inner,
		cache:   gcache.New(defaultTextEmbeddingCacheSize).LFU().Build(),
		store:   store,
		model:   cfg.Embedder.ProviderConfig().Model,
		dims:    dims,
		sLogger: slog.With("service", "CachedEmbeddingExtractor"),
		pending: map[string]int64{},
	}
}

func (c *CachedEmbeddingExtractor) GetTextEmbedding(ctx context.Context, text string) (*entity.EmbeddingItem, error) {
	if v, err := c.cache.Get(text); err == nil {
		c.sLogger.InfoContext(ctx, "GetTextEmbedding: memory hit", "text", text)
		c.mu.Lock()
		c.pending[text]++
		c.mu.Unlock()
		return v.(*entity.EmbeddingItem), nil
	}

	stored, err := c.store.Get(ctx, text, c.model, c.dims)
	if err != nil {
		c.sLogger.WarnContext(ctx, "GetTextEmbedding: postgres cache read failed", "error", err)
	} else if stored != nil {
		c.sLogger.InfoContext(ctx, "GetTextEmbedding: postgres hit", "text", text)
		_ = c.cache.Set(text, stored)
		return stored, nil
	}

	result, err := c.inner.GetTextEmbedding(ctx, text)
	if err != nil {
		return nil, err
	}
	_ = c.cache.Set(text, result)
	// Rows are keyed by the configured model, as Get reads them.
	item := *result
	item.Model = c.model
	if err := c.store.Save(ctx, text, c.dims, item); err != nil {
		c.sLogger.WarnContext(ctx, "GetTextEmbedding: postgres cache write failed", "error", err)
	}
	return result, nil
}

// FlushUsage writes the uses served from memory since the last flush to
// Postgres; on an error they are kept for the next flush.
func (c *CachedEmbeddingExtractor) FlushUsage(ctx context.Context) error {
	c.mu.Lock()
	counts := c.pending
	c.pending = map[string]int64{}
	c.mu.Unlock()
	if len(counts) == 0 {
		return nil
	}
	if err := c.store.AddUsage(ctx, c.model, c.dims, counts); err != nil {
		c.mu.Lock()
		for text, n := range counts {
			c.pending[text] += n
		}
		c.mu.Unlock()
		return err
	}
	return nil
}

func (c *CachedEmbeddingExtractor) GetImageEmbedding(ctx context.Context, image temp.Data) (*entity.EmbeddingItem, error) {
	return c.inner.GetImageEmbedding(ctx, image)
}

func (c *CachedEmbeddingExtractor) EmbedsVideoAsFrames() bool {
	return c.inner.EmbedsVideoAsFrames()
}

func (c *CachedEmbeddingExtractor) GetVideoEmbedding(ctx context.Context, video temp.Data) ([]entity.EmbeddingItem, error) {
	return c.inner.GetVideoEmbedding(ctx, video)
}
