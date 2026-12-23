package gapi

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/fikohc/memelo/common/helper"
	"github.com/fikohc/memelo/common/temp"
	"github.com/fikohc/memelo/storage-service/ocr/decision"
	"google.golang.org/genai"
)

// gcsUrl is a presigned URL of data Gemini can fetch: S3-backed data in
// Google Cloud Storage (decision.GcsOnly). Other data (e.g. in a local MinIO,
// which Gemini can't reach) has none and is sent by sendAs instead; that
// fallback of S3 data is logged with its reason.
func gcsUrl(ctx context.Context, data temp.Data, sendAs string, log *slog.Logger) (string, bool) {
	s3data, ok := data.(temp.S3BackedData)
	if !ok {
		return "", false
	}
	url, fallback := decision.GcsOnly(ctx, s3data)
	if url == "" {
		log.WarnContext(ctx, "presigned url not usable by Gemini, sending the data "+sendAs, "reason", fallback)
		return "", false
	}
	return url, true
}

// mediaPart is media for a Gemini request: a presigned URL of data in Google
// Cloud Storage, or else the data uploaded with the Files API.
func mediaPart(ctx context.Context, client *genai.Client, data temp.Data, mimeType string, log *slog.Logger) (*genai.Part, error) {
	if url, ok := gcsUrl(ctx, data, "by the Files API", log); ok {
		log.InfoContext(ctx, "media part: using signedUri", "uri", url)
		return genai.NewPartFromURI(url, mimeType), nil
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
