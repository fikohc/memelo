package functional_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/fikohc/memelo/common/temp"
	"github.com/fikohc/memelo/storage-service/conf"
	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/ocr"
	"github.com/fikohc/memelo/storage-service/storage"
	"github.com/google/uuid"
)

// countingTextEmbedder embeds texts only, counting the calls.
type countingTextEmbedder struct {
	calls atomic.Int32
}

func (e *countingTextEmbedder) GetTextEmbedding(context.Context, string) (*entity.EmbeddingItem, error) {
	e.calls.Add(1)
	return &entity.EmbeddingItem{Data: unitVector(int(e.calls.Load())), Model: "raw", Type: entity.EmbeddingTypeText}, nil
}
func (e *countingTextEmbedder) GetImageEmbedding(context.Context, temp.Data) (*entity.EmbeddingItem, error) {
	return nil, errors.New("not supported")
}
func (e *countingTextEmbedder) GetVideoEmbedding(context.Context, temp.Data) ([]entity.EmbeddingItem, error) {
	return nil, errors.New("not supported")
}
func (e *countingTextEmbedder) EmbedsVideoAsFrames() bool { return false }

// cacheConfig is a config whose embedder model is model.
func cacheConfig(model string) *conf.Config {
	return &conf.Config{
		Extracting: &conf.CommonExtractingConfig{EmbeddingDimensions: mockEmbeddingDimensions},
		Embedder:   &conf.EmbedderConfig{Gemini: &conf.EmbedderProviderConfig{Model: model}},
	}
}

func textEmbeddingUsage(t *testing.T, text, model string) (int64, bool) {
	t.Helper()
	var n int64
	err := testDb.QueryRow(`SELECT usage_count FROM text_embedding WHERE text_id = $1 AND model = $2`,
		storage.TextEmbeddingId(text), model).Scan(&n)
	if err != nil {
		return 0, false
	}
	return n, true
}

func TestTextEmbeddingCache_MemoryThenPostgres(t *testing.T) {
	ctx := context.Background()
	text := "cache test " + uuid.NewString()
	model := "model-" + uuid.NewString()

	inner := &countingTextEmbedder{}
	first := ocr.NewCachedEmbeddingExtractor(inner, testTextEmb, cacheConfig(model))
	want, err := first.GetTextEmbedding(ctx, text)
	if err != nil {
		t.Fatalf("GetTextEmbedding: %v", err)
	}
	for range 3 {
		if _, err := first.GetTextEmbedding(ctx, text); err != nil {
			t.Fatalf("GetTextEmbedding: %v", err)
		}
	}
	if got := inner.calls.Load(); got != 1 {
		t.Fatalf("embedder calls = %d, want 1", got)
	}
	if n, ok := textEmbeddingUsage(t, text, model); !ok || n != 1 {
		t.Fatalf("usage before flush = %d (row %v), want 1", n, ok)
	}

	// The memory hits are written by the flush.
	if err := first.FlushUsage(ctx); err != nil {
		t.Fatalf("FlushUsage: %v", err)
	}
	if n, _ := textEmbeddingUsage(t, text, model); n != 4 {
		t.Fatalf("usage after flush = %d, want 4", n)
	}

	// A new pod (empty memory) reads it from Postgres and counts the hit.
	second := ocr.NewCachedEmbeddingExtractor(inner, testTextEmb, cacheConfig(model))
	got, err := second.GetTextEmbedding(ctx, text)
	if err != nil {
		t.Fatalf("GetTextEmbedding: %v", err)
	}
	if inner.calls.Load() != 1 {
		t.Fatalf("embedder called on a postgres hit")
	}
	if len(got.Data) != len(want.Data) || got.Data[0] != want.Data[0] || got.Data[1] != want.Data[1] {
		t.Fatalf("postgres hit returned another vector")
	}
	if n, _ := textEmbeddingUsage(t, text, model); n != 5 {
		t.Fatalf("usage after postgres hit = %d, want 5", n)
	}

	// Another model does not see the row.
	other := ocr.NewCachedEmbeddingExtractor(inner, testTextEmb, cacheConfig(model+"-other"))
	if _, err := other.GetTextEmbedding(ctx, text); err != nil {
		t.Fatalf("GetTextEmbedding: %v", err)
	}
	if inner.calls.Load() != 2 {
		t.Fatalf("embedder calls = %d, want 2: another model must miss", inner.calls.Load())
	}
}

func TestTextEmbeddingCache_Evict(t *testing.T) {
	ctx := context.Background()
	model := "evict-" + uuid.NewString()
	texts := []string{"most used", "tie old", "tie new"}
	for _, text := range texts {
		item := entity.EmbeddingItem{Data: unitVector(1), Model: model, Type: entity.EmbeddingTypeText}
		if err := testTextEmb.Save(ctx, text, mockEmbeddingDimensions, item); err != nil {
			t.Fatalf("Save: %v", err)
		}
	}
	// Far above any other test's rows, so these are the most used.
	set := func(text string, n int64, ago string) {
		_, err := testDb.Exec(`UPDATE text_embedding SET usage_count = $1, last_used_at = now() - CAST($2 AS interval)
			WHERE text_id = $3 AND model = $4`, n, ago, storage.TextEmbeddingId(text), model)
		if err != nil {
			t.Fatalf("set usage: %v", err)
		}
	}
	set("most used", 1_000_000_002, "0 seconds")
	set("tie old", 1_000_000_001, "1 hour")
	set("tie new", 1_000_000_001, "1 minute")

	if _, err := testTextEmb.Evict(ctx, 2); err != nil {
		t.Fatalf("Evict: %v", err)
	}
	for text, kept := range map[string]bool{"most used": true, "tie new": true, "tie old": false} {
		if _, ok := textEmbeddingUsage(t, text, model); ok != kept {
			t.Errorf("%q kept = %v, want %v", text, ok, kept)
		}
	}
}
