package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"connectrpc.com/connect"
	"github.com/fikohc/memelo/common/helper"
	"github.com/google/uuid"

	v1 "github.com/fikohc/memelo/gen/proto/v1"
	"github.com/fikohc/memelo/gen/proto/v1/v1connect"
	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/key"
	"github.com/fikohc/memelo/storage-service/service"
)

// parseAccountIds parses a non-empty list of account id strings into uuid.UUIDs.
func parseAccountIds(ids []string) ([]uuid.UUID, error) {
	if len(ids) == 0 {
		return nil, fmt.Errorf("account_ids is empty")
	}
	result := make([]uuid.UUID, len(ids))
	for i, id := range ids {
		parsed, err := uuid.Parse(id)
		if err != nil {
			return nil, fmt.Errorf("error parsing account_ids[%d]: %w", i, err)
		}
		result[i] = parsed
	}
	return result, nil
}

type SearchServiceApi struct {
	crud    service.MemeCrudService
	slogger *slog.Logger
}

func (api *SearchServiceApi) UpdateMeme(ctx context.Context, req *v1.UpdateMemeRequest) (*v1.UpdateMemeResponse, error) {
	ctx = context.WithValue(ctx, key.AccountId, strings.Join(req.AccountIds, ","))

	accountIds, err := parseAccountIds(req.AccountIds)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}

	id, err := uuid.Parse(req.Id)
	if err != nil {
		return nil, fmt.Errorf("error parsing Id: %w", err)
	}

	if req.Original != nil || req.Thumbnail != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument,
			errors.New("media is replaced by an update_media request on "+StorageJobRequestTopicHint))
	}

	result, err := api.crud.UpdateMeme(ctx, service.UpdateMemeInput{
		Id:              id,
		AccountIds:      accountIds,
		OnScreenText:    req.OnScreenText,
		AudioTranscript: req.AudioTranscription,
		Caption:         req.Caption,
		AudioTrack:      req.AudioTrack,
		Tags:            tagNames(req.Tags),
	})
	if errors.Is(err, service.ErrMemeNotFound) {
		return nil, connect.NewError(connect.CodeNotFound, err)
	}
	if errors.Is(err, service.ErrUnknownTag) {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}
	if err != nil {
		api.slogger.ErrorContext(ctx, "UpdateMeme error", "id", req.Id, "err", err)
		return nil, err
	}

	return &v1.UpdateMemeResponse{Result: api.metadataToMemeDto(result)}, nil
}

func (api *SearchServiceApi) DeleteAll(ctx context.Context, request *v1.DeleteAllRequest) (*v1.DeleteAllResponse, error) {
	ctx = context.WithValue(ctx, key.AccountId, strings.Join(request.AccountIds, ","))

	api.slogger.InfoContext(ctx, "DeleteAll request", "accountIds", request.AccountIds)

	accountIds, err := parseAccountIds(request.AccountIds)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}

	if err = api.crud.DeleteAll(ctx, accountIds); err != nil {
		api.slogger.ErrorContext(ctx, "DeleteAll error", "accountIds", request.AccountIds, "err", err)
		return nil, err
	}

	api.slogger.InfoContext(ctx, "DeleteAll success", "accountIds", request.AccountIds)

	return &v1.DeleteAllResponse{}, nil
}

func (api *SearchServiceApi) DeleteMeme(ctx context.Context, request *v1.DeleteMemeRequest) (*v1.DeleteMemeResponse, error) {
	ctx = context.WithValue(ctx, key.AccountId, strings.Join(request.AccountIds, ","))

	api.slogger.InfoContext(ctx, "DeleteMeme request", "id", request.Id)

	accountIds, err := parseAccountIds(request.AccountIds)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}

	idUuid, err := uuid.Parse(request.Id)
	if err != nil {
		return nil, fmt.Errorf("error parsing Id: %w", err)
	}

	err = api.crud.DeleteMeme(ctx, accountIds, idUuid)
	if errors.Is(err, service.ErrMemeNotFound) {
		return nil, connect.NewError(connect.CodeNotFound, err)
	}
	if err != nil {
		api.slogger.ErrorContext(ctx, "DeleteMeme error", "id", request.Id, "err", err)
		return nil, err
	}

	api.slogger.InfoContext(ctx, "DeleteMeme success", "id", request.Id)

	return &v1.DeleteMemeResponse{Id: request.Id}, nil
}

func (api *SearchServiceApi) metadataToMemeDto(urls *service.MetadataWithUrls) *v1.MemeDto {
	dto := &v1.MemeDto{
		Id:        urls.Metadata.ImageId.String(),
		OcrResult: urls.Metadata.Result,
		MediaOriginal: &v1.ImageDto{
			Url: urls.UrlOriginal,
		},
		ImageThumbnail: &v1.ImageDto{
			Url:         urls.UrlThumb,
			ImageWidth:  helper.Addr(int32(urls.Metadata.ThumbSize.Width)),
			ImageHeight: helper.Addr(int32(urls.Metadata.ThumbSize.Height)),
		},
		Type:       string(urls.Metadata.Type),
		Edited:     urls.Metadata.Edited,
		Tags:       urls.Metadata.Tags,
		TagsEdited: urls.Metadata.TagsEdited,
		AccountId:  urls.Metadata.AccountId.String(),
	}

	if urls.Metadata.ImageSize != nil {
		dto.MediaOriginal.ImageWidth = helper.Addr(int32(urls.Metadata.ImageSize.Width))
		dto.MediaOriginal.ImageHeight = helper.Addr(int32(urls.Metadata.ImageSize.Height))
	}

	if urls.Metadata.ResultData != nil {
		dto.Caption = urls.Metadata.ResultData.Caption
		dto.OnScreenText = urls.Metadata.ResultData.OnScreenText
		dto.AudioTranscript = urls.Metadata.ResultData.AudioTranscript
		dto.AudioTrack = urls.Metadata.ResultData.AudioTrack
	}

	// TODO not now
	//if urls.Metadata.ResultPerVideoSlices != nil {
	//	dto.ResultDataByTime = helper.TransformSlice(
	//		urls.Metadata.ResultPerVideoSlices,
	//		make([]*v1.TimeCodeResultData, 0),
	//		func(slice entity.ResultPerVideoSlice) *v1.TimeCodeResultData {
	//			return &v1.TimeCodeResultData{
	//				Start: int32(slice.SliceStartTime),
	//				End:   int32(slice.SliceEndTime),
	//				Data: &v1.ResultData{
	//					OnScreenText:    slice.Result.OnScreenText,
	//					AudioTranscript: slice.Result.AudioTranscript,
	//					AudioTrack:      slice.Result.AudioTrack,
	//				},
	//			}
	//		})
	//}

	return dto
}

func (api *SearchServiceApi) SearchMeme(ctx context.Context, req *v1.SearchMemeRequest) (*v1.SearchMemeResponse, error) {
	ctx = context.WithValue(ctx, key.AccountId, strings.Join(req.AccountIds, ","))

	api.slogger.InfoContext(ctx, "SearchMeme request", "query", req.Query)

	accountIds, err := parseAccountIds(req.AccountIds)
	if err != nil {
		return nil, fmt.Errorf("error parsing AccountIds: %w", err)
	}

	afterId := pipelineAfterIDFromProto(req.AfterId)
	pageSize := int(req.PageSize)
	if pageSize == 0 {
		return nil, fmt.Errorf("invalid pageSize")
	}

	filter := entity.SearchFilter{Tags: req.Tags}
	if t := req.GetType(); t != "" {
		mt := entity.MetadataType(t)
		filter.Type = &mt
	}

	data, err := api.crud.SearchMeme(ctx, accountIds, req.Query, filter, afterId, pageSize)
	if err != nil {
		api.slogger.ErrorContext(ctx, "SearchMeme error", "query", req.Query)
		return nil, err
	}

	api.slogger.Info("SearchMeme response", "count", len(data.Result))

	return &v1.SearchMemeResponse{
		Results: helper.TransformSlice(
			data.Result,
			make([]*v1.MemeDto, len(data.Result)),
			api.metadataToMemeDto),
		LastId: pipelineAfterIDToProto(data.AfterID),
	}, nil
}

// StorageJobRequestTopicHint names the topic jobs are submitted to, for errors.
const StorageJobRequestTopicHint = "the storage job request topic"

// CreateMeme is not served: a meme is created by a create_meme request on the
// storage job request topic, and its result is published on the response topic.
func (api *SearchServiceApi) CreateMeme(context.Context, *v1.CreateMemeRequest) (*v1.CreateMemeResponse, error) {
	return nil, connect.NewError(connect.CodeUnimplemented,
		errors.New("CreateMeme is not served: submit a create_meme request on "+StorageJobRequestTopicHint))
}

func (api *SearchServiceApi) GetMeme(ctx context.Context, req *v1.GetMemeRequest) (*v1.GetMemeResponse, error) {
	ctx = context.WithValue(ctx, key.AccountId, strings.Join(req.AccountIds, ","))

	accountIds, err := parseAccountIds(req.AccountIds)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}

	id, err := uuid.Parse(req.Id)
	if err != nil {
		return nil, fmt.Errorf("error parsing Id: %w", err)
	}

	api.slogger.InfoContext(ctx, "GetMeme request", "id", id)
	result, err := api.crud.GetMeme(ctx, accountIds, id)
	if errors.Is(err, service.ErrMemeNotFound) {
		return nil, connect.NewError(connect.CodeNotFound, err)
	}
	if err != nil {
		api.slogger.ErrorContext(ctx, "GetMeme error", "id", req.Id, "err", err)
		return nil, err
	}

	return &v1.GetMemeResponse{Result: api.metadataToMemeDto(result)}, nil
}

func (api *SearchServiceApi) GetRandomMeme(ctx context.Context, req *v1.GetRandomMemeRequest) (*v1.GetRandomMemeResponse, error) {
	ctx = context.WithValue(ctx, key.AccountId, strings.Join(req.AccountIds, ","))

	accountIds, err := parseAccountIds(req.AccountIds)
	if err != nil {
		return nil, fmt.Errorf("error parsing AccountIds: %w", err)
	}

	mediaType := entity.MetadataType(req.GetType())

	api.slogger.InfoContext(ctx, "GetRandomMeme request", "accountIds", req.AccountIds, "type", req.GetType())
	result, err := api.crud.GetRandomMeme(ctx, accountIds, mediaType)
	if errors.Is(err, service.ErrMemeNotFound) {
		return nil, connect.NewError(connect.CodeNotFound, err)
	}
	if err != nil {
		api.slogger.ErrorContext(ctx, "GetRandomMeme error", "err", err)
		return nil, err
	}

	return &v1.GetRandomMemeResponse{Result: api.metadataToMemeDto(result)}, nil
}

func NewSearchServiceApi(crud service.MemeCrudService) v1connect.SearchServiceHandler {
	return &SearchServiceApi{
		crud:    crud,
		slogger: slog.With("service", "SearchServiceApi"),
	}
}

// tagNames: nil when the request leaves the tags alone.
func tagNames(t *v1.TagNames) *[]string {
	if t == nil {
		return nil
	}
	names := t.GetNames()
	if names == nil {
		names = []string{}
	}
	return &names
}
