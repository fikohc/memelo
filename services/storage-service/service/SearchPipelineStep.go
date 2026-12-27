package service

import (
	"context"
	"log/slog"

	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/google/uuid"
)

// PipelineAfterID is the pagination cursor returned by the search pipeline:
// the searcher to resume on the next call, and that searcher's cursor. Both
// travel to the clients (Telegram's next_offset is at most 64 bytes), so
// searcher names are short.
type PipelineAfterID struct {
	SearcherName string
	Cursor       entity.Cursor
}

type SearchPipelineStep interface {
	GetIndex() int
	GetName() string
	Search(ctx context.Context, accountIds []uuid.UUID, query string, filter entity.SearchFilter, after entity.Cursor, size int) ([]*entity.MemeMetadata, entity.Cursor, error)
}

type SearcherBase struct {
	Name    string
	Index   int
	slogger *slog.Logger
}

func (b SearcherBase) GetName() string { return b.Name }
func (b SearcherBase) GetIndex() int   { return b.Index }
