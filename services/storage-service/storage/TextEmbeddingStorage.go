package storage

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// textEmbeddingNamespace makes a query text's id: uuidv5(namespace, text).
var textEmbeddingNamespace = uuid.MustParse("6f1d3c52-8a0e-4b7f-9d2a-3e5c7b9a1f40")

// TextEmbeddingId is the id of a query text in text_embedding.
func TextEmbeddingId(text string) uuid.UUID {
	return uuid.NewSHA1(textEmbeddingNamespace, []byte(text))
}

// Named parameters of the text_embedding queries.
const (
	argTextId     = "text_id"
	argModel      = "model"
	argDimensions = "dimensions"
)

// A Postgres hit counts itself.
const getTextEmbeddingSql = `
UPDATE text_embedding SET usage_count = usage_count + 1, last_used_at = now()
WHERE text_id = @text_id AND model = @model AND dimensions = @dimensions
RETURNING embedding::text AS embedding`

const saveTextEmbeddingSql = `
INSERT INTO text_embedding (text_id, model, dimensions, text, embedding)
VALUES (@text_id, @model, @dimensions, @text, CAST(@embedding AS vector))
ON CONFLICT (text_id, model, dimensions) DO NOTHING`

const addTextEmbeddingUsageSql = `
UPDATE text_embedding t SET usage_count = t.usage_count + u.n, last_used_at = now()
FROM unnest(CAST(@ids AS uuid[]), CAST(@counts AS bigint[])) AS u(text_id, n)
WHERE t.text_id = u.text_id AND t.model = @model AND t.dimensions = @dimensions`

// Keeps the max_rows most used rows, the most recently used first on a tie.
const evictTextEmbeddingsSql = `
DELETE FROM text_embedding WHERE (text_id, model, dimensions) IN (
    SELECT text_id, model, dimensions FROM text_embedding
    ORDER BY usage_count DESC, last_used_at DESC
    OFFSET @max_rows)`

// TextEmbeddingStorageImpl is the Postgres cache of search query embeddings
// (table text_embedding). It implements ocr.TextEmbeddingCache.
type TextEmbeddingStorageImpl struct {
	db *gorm.DB
}

func NewTextEmbeddingStorage(db *gorm.DB) *TextEmbeddingStorageImpl {
	return &TextEmbeddingStorageImpl{db: db}
}

// Get returns the cached embedding of text and counts the use, or nil if
// there is none.
func (s *TextEmbeddingStorageImpl) Get(ctx context.Context, text, model string, dims int) (*entity.EmbeddingItem, error) {
	var rows []struct {
		Embedding string `gorm:"column:embedding"`
	}
	args := map[string]any{argTextId: TextEmbeddingId(text), argModel: model, argDimensions: dims}
	if err := s.db.WithContext(ctx).Raw(getTextEmbeddingSql, args).Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("text embedding: get failed: %w", err)
	}
	if len(rows) == 0 {
		return nil, nil
	}
	var data []float32
	if err := json.Unmarshal([]byte(rows[0].Embedding), &data); err != nil {
		return nil, fmt.Errorf("text embedding: decode vector failed: %w", err)
	}
	return &entity.EmbeddingItem{Data: data, Model: model, Type: entity.EmbeddingTypeText}, nil
}

// Save stores the embedding of text under item.Model; an existing row is
// kept.
func (s *TextEmbeddingStorageImpl) Save(ctx context.Context, text string, dims int, item entity.EmbeddingItem) error {
	if len(item.Data) == 0 {
		return ErrEmbeddingWithoutVector
	}
	vector, err := vectorArg(item)
	if err != nil {
		return err
	}
	args := map[string]any{
		argTextId: TextEmbeddingId(text), argModel: item.Model, argDimensions: dims, "text": text, "embedding": vector,
	}
	if err := s.db.WithContext(ctx).Exec(saveTextEmbeddingSql, args).Error; err != nil {
		return fmt.Errorf("text embedding: save failed: %w", err)
	}
	return nil
}

// AddUsage adds counts (uses by text) to the rows of model and dims; texts
// without a row are ignored.
func (s *TextEmbeddingStorageImpl) AddUsage(ctx context.Context, model string, dims int, counts map[string]int64) error {
	if len(counts) == 0 {
		return nil
	}
	ids := make(pgUuidArray, 0, len(counts))
	ns := make(pgInt64Array, 0, len(counts))
	for text, n := range counts {
		ids = append(ids, TextEmbeddingId(text))
		ns = append(ns, n)
	}
	args := map[string]any{"ids": ids, "counts": ns, argModel: model, argDimensions: dims}
	if err := s.db.WithContext(ctx).Exec(addTextEmbeddingUsageSql, args).Error; err != nil {
		return fmt.Errorf("text embedding: add usage failed: %w", err)
	}
	return nil
}

// Evict deletes all but the maxRows most used rows and returns how many it
// deleted.
func (s *TextEmbeddingStorageImpl) Evict(ctx context.Context, maxRows int) (int64, error) {
	res := s.db.WithContext(ctx).Exec(evictTextEmbeddingsSql, map[string]any{"max_rows": maxRows})
	if res.Error != nil {
		return 0, fmt.Errorf("text embedding: evict failed: %w", res.Error)
	}
	return res.RowsAffected, nil
}

// pgInt64Array is sent as one Postgres array literal, as pgTextArray.
type pgInt64Array []int64

func (a pgInt64Array) Value() (driver.Value, error) {
	parts := make([]string, len(a))
	for i, n := range a {
		parts[i] = strconv.FormatInt(n, 10)
	}
	return "{" + strings.Join(parts, ",") + "}", nil
}
