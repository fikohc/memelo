package service

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	"github.com/fikohc/memelo/common/helper"
	v1 "github.com/fikohc/memelo/gen/proto/v1"
	"github.com/fikohc/memelo/gen/proto/v1/v1connect"
	"github.com/fikohc/memelo/telegram-service/conf"
	"github.com/fikohc/memelo/telegram-service/entity"
	"github.com/google/uuid"
)

type StorageConnector interface {
	ProcessSearchQuery(
		ctx context.Context,
		accountId uuid.UUID,
		params entity.SearchParams,
		pageSize int,
	) (*entity.SearchQueryResult, error)

	// GetMeme reads a stored meme for the reply to its creation.
	GetMeme(ctx context.Context, accountId uuid.UUID, memeId uuid.UUID) (*entity.MemeCreateResult, error)

	DeleteMeme(ctx context.Context, accountId uuid.UUID, memeId uuid.UUID) error

	GetRandomMeme(ctx context.Context, accountId uuid.UUID, mediaType string) (*entity.MemeSearchResult, error)

	StartRecomputeById(ctx context.Context, accountId uuid.UUID, memeId uuid.UUID) error

	// ListTags is the tag vocabulary's names, sorted.
	ListTags(ctx context.Context) ([]string, error)
}

type StorageConnectorImpl struct {
	cl          v1connect.SearchServiceClient
	recomputeCl v1connect.RecomputeServiceClient
	tagsCl      v1connect.TagServiceClient
	log         *slog.Logger
}

func (s *StorageConnectorImpl) DeleteMeme(ctx context.Context, accountId uuid.UUID, memeId uuid.UUID) error {
	_, err := s.cl.DeleteMeme(ctx, &v1.DeleteMemeRequest{
		AccountIds: []string{accountId.String()},
		Id:         memeId.String(),
	})
	if err != nil {
		return fmt.Errorf("DeleteMeme failed: accountId=%s memeId=%s %w", accountId, memeId, err)
	}
	return nil
}

func (s *StorageConnectorImpl) ProcessSearchQuery(
	ctx context.Context,
	accountId uuid.UUID,
	params entity.SearchParams,
	pageSize int,
) (*entity.SearchQueryResult, error) {
	req := &v1.SearchMemeRequest{
		AccountIds: []string{accountId.String()},
		Query:      params.Query,
		PageSize:   int32(pageSize),
		Type:       params.Type,
		Tags:       params.Tags,
	}
	if params.Pagination != nil {
		req.AfterId = &v1.PipelinePagination{
			Searcher:     params.Pagination.Searcher,
			SortingAfter: params.Pagination.SortingAfter,
		}
	}

	response, err := s.cl.SearchMeme(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("storageService: search_pipeline meme query failed query: %s : %w", params.Query, err)
	}

	results := helper.TransformSlice(
		response.Results,
		make([]entity.MemeSearchResult, len(response.Results)),
		func(dto *v1.MemeDto) entity.MemeSearchResult {
			result := entity.MemeSearchResult{
				Id: dto.GetId(),
			}
			if dto.GetMediaOriginal() != nil {
				result.MediaUrl = dto.GetMediaOriginal().GetUrl()
				result.MediaWidth = int(dto.GetMediaOriginal().GetImageWidth())
				result.MediaHeight = int(dto.GetMediaOriginal().GetImageHeight())
			}
			if dto.GetImageThumbnail() != nil {
				result.ThumbUrl = dto.GetImageThumbnail().GetUrl()
				result.ThumbWidth = int(dto.GetImageThumbnail().GetImageWidth())
				result.ThumbHeight = int(dto.GetImageThumbnail().GetImageHeight())
			}
			result.Type = dto.GetType()
			result.Caption = dto.GetCaption()
			return result
		})

	qr := &entity.SearchQueryResult{Results: results}
	if last := response.GetLastId(); last != nil {
		qr.Pagination = &entity.PaginationOffset{
			Searcher:     last.GetSearcher(),
			SortingAfter: last.GetSortingAfter(),
		}
	}
	return qr, nil
}

func (s *StorageConnectorImpl) GetMeme(ctx context.Context, accountId uuid.UUID, memeId uuid.UUID) (*entity.MemeCreateResult, error) {
	response, err := s.cl.GetMeme(ctx, &v1.GetMemeRequest{AccountIds: []string{accountId.String()}, Id: memeId.String()})
	if err != nil {
		return nil, fmt.Errorf("storageService: get meme failed: memeId=%s: %w", memeId, err)
	}
	dto := response.GetResult()
	if dto == nil {
		return nil, fmt.Errorf("storageService: meme %s not found", memeId)
	}
	return &entity.MemeCreateResult{
		Id:       memeId,
		Text:     dto.GetOcrResult(),
		Caption:  dto.GetCaption(),
		Tags:     dto.GetTags(),
		MediaUrl: dto.GetMediaOriginal().GetUrl(),
	}, nil
}

func (s *StorageConnectorImpl) GetRandomMeme(ctx context.Context, accountId uuid.UUID, mediaType string) (*entity.MemeSearchResult, error) {
	req := &v1.GetRandomMemeRequest{AccountIds: []string{accountId.String()}}
	if mediaType != "" {
		req.Type = &mediaType
	}

	response, err := s.cl.GetRandomMeme(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("StorageConnector: GetRandomMeme failed: %w", err)
	}

	dto := response.GetResult()
	if dto == nil {
		return nil, nil
	}

	result := &entity.MemeSearchResult{
		Id:      dto.GetId(),
		Type:    dto.GetType(),
		Caption: dto.GetCaption(),
	}
	if dto.GetMediaOriginal() != nil {
		result.MediaUrl = dto.GetMediaOriginal().GetUrl()
		result.MediaWidth = int(dto.GetMediaOriginal().GetImageWidth())
		result.MediaHeight = int(dto.GetMediaOriginal().GetImageHeight())
	}
	if dto.GetImageThumbnail() != nil {
		result.ThumbUrl = dto.GetImageThumbnail().GetUrl()
		result.ThumbWidth = int(dto.GetImageThumbnail().GetImageWidth())
		result.ThumbHeight = int(dto.GetImageThumbnail().GetImageHeight())
	}
	return result, nil
}

func (s *StorageConnectorImpl) StartRecomputeById(ctx context.Context, accountId uuid.UUID, memeId uuid.UUID) error {
	_, err := s.recomputeCl.StartRecompute(ctx, &v1.RecomputeRequest{
		AccountIds: []string{accountId.String()},
		MemeId:     memeId.String(),
		Options: &v1.RecomputeOptions{
			ComputeExtractor:   true,
			ComputeEmbedding:   true,
			UpdateStorageItems: true,
		},
	})
	if err != nil {
		return fmt.Errorf("StartRecomputeById failed: accountId=%s memeId=%s: %w", accountId, memeId, err)
	}
	return nil
}

func NewStorageConnector(config *conf.Config) (StorageConnector, error) {
	cl := v1connect.NewSearchServiceClient(http.DefaultClient, config.StorageService.Uri)
	recomputeCl := v1connect.NewRecomputeServiceClient(http.DefaultClient, config.StorageService.Uri)
	return &StorageConnectorImpl{
		cl:          cl,
		recomputeCl: recomputeCl,
		tagsCl:      v1connect.NewTagServiceClient(http.DefaultClient, config.StorageService.Uri),
		log:         slog.With("service", "StorageConnectorService"),
	}, nil
}

func (s *StorageConnectorImpl) ListTags(ctx context.Context) ([]string, error) {
	resp, err := s.tagsCl.ListTags(ctx, &v1.ListTagsRequest{})
	if err != nil {
		return nil, fmt.Errorf("storageService: list tags failed: %w", err)
	}
	names := make([]string, 0, len(resp.GetTags()))
	for _, t := range resp.GetTags() {
		names = append(names, t.GetName())
	}
	slices.Sort(names)
	return names, nil
}
