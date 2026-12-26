package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"connectrpc.com/connect"
	"github.com/fikohc/memelo/common/helper"
	v1 "github.com/fikohc/memelo/gen/proto/v1"
	"github.com/fikohc/memelo/gen/proto/v1/v1connect"
	service2 "github.com/fikohc/memelo/storage-service/service"
	"github.com/google/uuid"
)

type ExportServiceApi struct {
	slogger *slog.Logger
	service service2.ExportService
}

func (e ExportServiceApi) ExportImages(ctx context.Context, request *v1.ExportRequest, c *connect.ServerStream[v1.ExportResponseChunk]) error {
	var accountIds []uuid.UUID
	var id *uuid.UUID
	var err error

	// No account ids exports every account.
	if len(request.AccountIds) > 0 {
		if accountIds, err = parseAccountIds(request.AccountIds); err != nil {
			return connect.NewError(connect.CodeInvalidArgument, err)
		}
	}

	id, err = helper.IdUuid(request)
	if err != nil {
		return fmt.Errorf("id uuid: %w", err)
	}
	if id != nil && len(accountIds) == 0 {
		return connect.NewError(connect.CodeInvalidArgument, errors.New("account_ids are required to export one meme"))
	}

	e.slogger.InfoContext(ctx, "Export: started")

	sent := 0
	callback := func(ctx context.Context, items []service2.ExportItem) error {
		for _, item := range items {

			chunk := v1.ExportResponseChunk{
				OcrResult: item.Metadata.Result,
				OriginalImage: &v1.ExportImageDto{
					Data: item.ImageOriginal,
				},
				ThumbnailImage: &v1.ExportImageDto{
					Data: item.ImageThumbnail,
				},
			}

			chunk.Embedding = make([]*v1.ExportImageEmbedding, len(item.Metadata.EmbeddingList))
			for i, emb := range item.Metadata.EmbeddingList {
				chunk.Embedding[i] = &v1.ExportImageEmbedding{
					Data:      emb.Data,
					Model:     emb.Model,
					Type:      emb.Type,
					TimeStart: int32(emb.TimeStart),
					TimeEnd:   int32(emb.TimeEnd),
				}
			}

			if item.Metadata.ImageSize != nil {
				chunk.OriginalImage.Width = int32(item.Metadata.ImageSize.Width)
				chunk.OriginalImage.Height = int32(item.Metadata.ImageSize.Height)
			}

			if item.Metadata.ThumbSize != nil {
				chunk.ThumbnailImage.Width = int32(item.Metadata.ThumbSize.Width)
				chunk.ThumbnailImage.Height = int32(item.Metadata.ThumbSize.Height)
			}

			err := c.Send(&chunk)
			if err != nil {
				return fmt.Errorf("send chunk failed: %w", err)
			}

			sent++
			if sent%10 == 0 {
				e.slogger.DebugContext(ctx, "export: progress", "sent", sent)
			}
		}

		return nil
	}

	err = e.service.Export(ctx, accountIds, id, callback)
	if err != nil {
		return fmt.Errorf("export failed: %w", err)
	}

	e.slogger.Info("export finished", "sent", sent)
	return nil
}

func NewExportServiceApi(service service2.ExportService) v1connect.ExportServiceHandler {
	return &ExportServiceApi{
		service: service,
		slogger: slog.With("service", "SearchServiceApi"),
	}
}
