package service

import (
	"context"
	"fmt"
	"log/slog"
	"slices"

	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/google/uuid"
)

type SearchServiceResponse struct {
	AfterID *PipelineAfterID
	Result  []*entity.MemeMetadata
}

type SearchService interface {
	Search(ctx context.Context, accountIds []uuid.UUID, query string, filter entity.SearchFilter, afterId *PipelineAfterID, size int) (*SearchServiceResponse, error)
}

type SearchServiceImpl struct {
	searchers []SearchPipelineStep
	slogger   *slog.Logger
}

func (m *SearchServiceImpl) Search(
	ctx context.Context,
	accountIds []uuid.UUID,
	query string,
	filter entity.SearchFilter,
	afterId *PipelineAfterID,
	size int,
) (*SearchServiceResponse, error) {
	var encounteredLastSearcher = true
	var skipUntilName string
	var resumeCursor entity.Cursor

	if afterId != nil {
		encounteredLastSearcher = false
		skipUntilName = afterId.SearcherName
		resumeCursor = afterId.Cursor
	}

	for _, searcher := range m.searchers {
		searcherName := searcher.GetName()

		if !encounteredLastSearcher && searcherName != skipUntilName {
			continue
		}

		var cursor entity.Cursor
		if !encounteredLastSearcher && searcherName == skipUntilName {
			cursor = resumeCursor
			encounteredLastSearcher = true
		}

		m.slogger.DebugContext(ctx, "Start searcher",
			"searcher", searcherName)

		data, returnedKey, err := searcher.Search(ctx, accountIds, query, filter, cursor, size)

		m.slogger.DebugContext(ctx, "End searcher",
			"searcher", searcherName,
			"results", len(data))

		if err != nil {
			return nil, fmt.Errorf("searcher %s failed: %w", searcherName, err)
		}

		if len(data) > 0 {
			var nextAfterID *PipelineAfterID
			if returnedKey != "" {
				nextAfterID = &PipelineAfterID{
					SearcherName: searcherName,
					Cursor:       returnedKey,
				}
			}
			return &SearchServiceResponse{
				AfterID: nextAfterID,
				Result:  data,
			}, nil
		}
	}

	return &SearchServiceResponse{
		AfterID: nil,
		Result:  make([]*entity.MemeMetadata, 0),
	}, nil
}

func NewSearchServiceImpl(searchers []SearchPipelineStep) SearchService {
	slices.SortFunc(searchers, func(a SearchPipelineStep, b SearchPipelineStep) int {
		return a.GetIndex() - b.GetIndex()
	})
	return &SearchServiceImpl{
		searchers: searchers,
		slogger:   slog.With("service", "SearchService"),
	}
}
