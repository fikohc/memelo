package gapi

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/fikohc/memelo/common/helper"
	"github.com/fikohc/memelo/common/temp"
	"google.golang.org/genai"
)

// mediaPart is media for a Gemini request: a presigned URL of S3-backed
// data, or else the data uploaded with the Files API.
func mediaPart(ctx context.Context, client *genai.Client, data temp.Data, mimeType string, log *slog.Logger) (*genai.Part, error) {
	if s3data, ok := data.(temp.S3BackedData); ok {
		if url, err := s3data.GetPresignedUrl(ctx); err == nil {
			log.InfoContext(ctx, "media part: using signedUri", "uri", url)
			return genai.NewPartFromURI(url, mimeType), nil
		}
	}

	log.InfoContext(ctx, "media part: uploading via Files API")
	reader, err := data.Reader()
	if err != nil {
		return nil, fmt.Errorf("read data: %w", err)
	}
	defer helper.QuietClose(reader, log)

	file, err := client.Files.Upload(ctx, reader, &genai.UploadFileConfig{MIMEType: mimeType})
	if err != nil {
		return nil, fmt.Errorf("upload file: %w", err)
	}
	return genai.NewPartFromURI(file.URI, mimeType), nil
}
