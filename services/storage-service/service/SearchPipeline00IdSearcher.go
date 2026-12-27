package service

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/storage"
	"github.com/google/uuid"
)

type IdSearcher struct {
	SearcherBase

	metadata storage.MetadataStorageService
}

func (s IdSearcher) Search(ctx context.Context, accountIds []uuid.UUID, query string, _ entity.SearchFilter, after entity.Cursor, size int) ([]*entity.MemeMetadata, entity.Cursor, error) {
	if query == "" || after != "" {
		return []*entity.MemeMetadata{}, "", nil
	}
	s.slogger.InfoContext(ctx, "search", "query", query, "after", after, "size", size)

	idUuid, err := uuid.Parse(query)
	if err != nil {
		return []*entity.MemeMetadata{}, "", nil
	}

	result, err := s.metadata.GetById(ctx, accountIds, idUuid)
	if err != nil {
		return nil, "", fmt.Errorf("searcher %s failed: %w", s.GetName(), err)
	}

	if result == nil {
		return []*entity.MemeMetadata{}, "", nil
	}

	return []*entity.MemeMetadata{result}, "", nil
}

func NewIdSearcher(m storage.MetadataStorageService) SearchPipelineStep {
	name := "id"
	return &IdSearcher{
		SearcherBase: SearcherBase{Name: name, Index: 0, slogger: slog.With("service", name)},
		metadata:     m,
	}
}
