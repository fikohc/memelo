package ocr

import (
	"context"
	"errors"
	"testing"

	"github.com/fikohc/memelo/common/temp"
	"github.com/fikohc/memelo/storage-service/conf"
	"github.com/fikohc/memelo/storage-service/entity"
)

type fakeTextEmbedder struct{ calls int }

func (f *fakeTextEmbedder) GetTextEmbedding(context.Context, string) (*entity.EmbeddingItem, error) {
	f.calls++
	return &entity.EmbeddingItem{Data: []float32{1, 2}, Model: "raw", Type: entity.EmbeddingTypeText}, nil
}
func (f *fakeTextEmbedder) GetImageEmbedding(context.Context, temp.Data) (*entity.EmbeddingItem, error) {
	return nil, nil
}
func (f *fakeTextEmbedder) GetVideoEmbedding(context.Context, temp.Data) ([]entity.EmbeddingItem, error) {
	return nil, nil
}
func (f *fakeTextEmbedder) EmbedsVideoAsFrames() bool { return false }

type fakeTextCache struct {
	rows     map[string]entity.EmbeddingItem
	usage    map[string]int64
	getErr   error
	saveErr  error
	usageErr error
}

func newFakeTextCache() *fakeTextCache {
	return &fakeTextCache{rows: map[string]entity.EmbeddingItem{}, usage: map[string]int64{}}
}

func (f *fakeTextCache) Get(_ context.Context, text, model string, _ int) (*entity.EmbeddingItem, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	item, ok := f.rows[model+"|"+text]
	if !ok {
		return nil, nil
	}
	f.usage[text]++
	return &item, nil
}

func (f *fakeTextCache) Save(_ context.Context, text string, _ int, item entity.EmbeddingItem) error {
	if f.saveErr != nil {
		return f.saveErr
	}
	f.rows[item.Model+"|"+text] = item
	f.usage[text] = 1
	return nil
}

func (f *fakeTextCache) AddUsage(_ context.Context, _ string, _ int, counts map[string]int64) error {
	if f.usageErr != nil {
		return f.usageErr
	}
	for text, n := range counts {
		f.usage[text] += n
	}
	return nil
}

func testCacheConfig() *conf.Config {
	return &conf.Config{
		Extracting: &conf.CommonExtractingConfig{EmbeddingDimensions: 2},
		Embedder:   &conf.EmbedderConfig{Gemini: &conf.EmbedderProviderConfig{Model: "m"}},
	}
}

func TestCachedEmbeddingExtractor_Levels(t *testing.T) {
	ctx := context.Background()
	inner, store := &fakeTextEmbedder{}, newFakeTextCache()
	c := NewCachedEmbeddingExtractor(inner, store, testCacheConfig())

	if _, err := c.GetTextEmbedding(ctx, "q"); err != nil {
		t.Fatal(err)
	}
	if inner.calls != 1 {
		t.Fatalf("embedder calls = %d, want 1", inner.calls)
	}
	if _, ok := store.rows["m|q"]; !ok {
		t.Fatalf("not saved under the configured model: %v", store.rows)
	}

	// memory hits are counted only by the flush
	_, _ = c.GetTextEmbedding(ctx, "q")
	_, _ = c.GetTextEmbedding(ctx, "q")
	if store.usage["q"] != 1 {
		t.Fatalf("usage before flush = %d, want 1", store.usage["q"])
	}
	if err := c.FlushUsage(ctx); err != nil {
		t.Fatal(err)
	}
	if store.usage["q"] != 3 {
		t.Fatalf("usage after flush = %d, want 3", store.usage["q"])
	}

	// a fresh extractor (another pod) hits Postgres
	c2 := NewCachedEmbeddingExtractor(inner, store, testCacheConfig())
	if _, err := c2.GetTextEmbedding(ctx, "q"); err != nil {
		t.Fatal(err)
	}
	if inner.calls != 1 || store.usage["q"] != 4 {
		t.Fatalf("calls = %d usage = %d, want 1 and 4", inner.calls, store.usage["q"])
	}
}

func TestCachedEmbeddingExtractor_StoreErrorsDoNotFailSearch(t *testing.T) {
	ctx := context.Background()
	inner, store := &fakeTextEmbedder{}, newFakeTextCache()
	store.getErr, store.saveErr = errors.New("db down"), errors.New("db down")
	c := NewCachedEmbeddingExtractor(inner, store, testCacheConfig())

	got, err := c.GetTextEmbedding(ctx, "q")
	if err != nil || got == nil || inner.calls != 1 {
		t.Fatalf("got %v, err %v, calls %d: want the embedder's result", got, err, inner.calls)
	}
}

func TestCachedEmbeddingExtractor_FlushKeepsCountsOnError(t *testing.T) {
	ctx := context.Background()
	store := newFakeTextCache()
	c := NewCachedEmbeddingExtractor(&fakeTextEmbedder{}, store, testCacheConfig())
	_, _ = c.GetTextEmbedding(ctx, "q")
	_, _ = c.GetTextEmbedding(ctx, "q")

	store.usageErr = errors.New("db down")
	if err := c.FlushUsage(ctx); err == nil {
		t.Fatal("want the store error")
	}
	store.usageErr = nil
	if err := c.FlushUsage(ctx); err != nil {
		t.Fatal(err)
	}
	if store.usage["q"] != 2 {
		t.Fatalf("usage = %d, want 2: the failed flush's count must be retried", store.usage["q"])
	}
}
