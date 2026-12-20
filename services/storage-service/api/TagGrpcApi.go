package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	v1 "github.com/fikohc/memelo/gen/proto/v1"
	"github.com/fikohc/memelo/gen/proto/v1/v1connect"
	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/service"
	"github.com/fikohc/memelo/storage-service/storage"
)

// TagGrpcApi manages the global tag vocabulary.
type TagGrpcApi struct {
	tags    service.TagService
	slogger *slog.Logger
}

func NewTagGrpcApi(tags service.TagService) v1connect.TagServiceHandler {
	return &TagGrpcApi{tags: tags, slogger: slog.With("service", "TagGrpcApi")}
}

func (a *TagGrpcApi) ListTags(ctx context.Context, _ *v1.ListTagsRequest) (*v1.ListTagsResponse, error) {
	tags, err := a.tags.List(ctx)
	if err != nil {
		return nil, a.toConnectError(ctx, "ListTags", err)
	}
	dtos := make([]*v1.TagDto, len(tags))
	for i := range tags {
		dtos[i] = toTagDto(&tags[i])
	}
	return &v1.ListTagsResponse{Tags: dtos}, nil
}

func (a *TagGrpcApi) CreateTag(ctx context.Context, req *v1.CreateTagRequest) (*v1.CreateTagResponse, error) {
	tag, err := a.tags.Create(ctx, service.TagInput{Name: req.Name, Description: req.Description, Threshold: req.Threshold})
	if err != nil {
		return nil, a.toConnectError(ctx, "CreateTag", err)
	}
	a.slogger.InfoContext(ctx, "tag created", "id", tag.Id, "name", tag.Name)
	return &v1.CreateTagResponse{Tag: toTagDto(tag)}, nil
}

func (a *TagGrpcApi) UpdateTag(ctx context.Context, req *v1.UpdateTagRequest) (*v1.UpdateTagResponse, error) {
	id, err := uuid.Parse(req.Id)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("error parsing Id: %w", err))
	}
	tag, err := a.tags.Update(ctx, id, service.TagInput{Name: req.Name, Description: req.Description, Threshold: req.Threshold})
	if err != nil {
		return nil, a.toConnectError(ctx, "UpdateTag", err)
	}
	a.slogger.InfoContext(ctx, "tag updated", "id", tag.Id, "name", tag.Name)
	return &v1.UpdateTagResponse{Tag: toTagDto(tag)}, nil
}

func (a *TagGrpcApi) DeleteTag(ctx context.Context, req *v1.DeleteTagRequest) (*v1.DeleteTagResponse, error) {
	id, err := uuid.Parse(req.Id)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("error parsing Id: %w", err))
	}
	if err := a.tags.Delete(ctx, id); err != nil {
		return nil, a.toConnectError(ctx, "DeleteTag", err)
	}
	a.slogger.InfoContext(ctx, "tag deleted", "id", id)
	return &v1.DeleteTagResponse{}, nil
}

func (a *TagGrpcApi) toConnectError(ctx context.Context, op string, err error) error {
	switch {
	case errors.Is(err, service.ErrInvalidTag):
		return connect.NewError(connect.CodeInvalidArgument, err)
	case errors.Is(err, storage.ErrTagExists):
		return connect.NewError(connect.CodeAlreadyExists, err)
	case errors.Is(err, storage.ErrTagNotFound):
		return connect.NewError(connect.CodeNotFound, err)
	}
	a.slogger.ErrorContext(ctx, op+" error", "err", err)
	return err
}

func toTagDto(t *entity.Tag) *v1.TagDto {
	return &v1.TagDto{
		Id:          t.Id.String(),
		Name:        t.Name,
		Description: t.Description,
		Threshold:   t.Threshold,
	}
}
