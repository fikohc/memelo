package decision

import (
	"context"
	"encoding/base64"
	"fmt"
	"log/slog"

	"github.com/fikohc/memelo/common/temp"
)

// Media is the image of a tagging request: a URL the provider fetches, or,
// when there is none, the bytes base64-encoded.
type Media struct {
	Url      string
	Base64   string
	MimeType string
}

// DataURL is the media as one URL: Url, or a base64 data URL.
func (m Media) DataURL() string {
	if m.Url != "" {
		return m.Url
	}
	return "data:" + m.MimeType + ";base64," + m.Base64
}

// MediaOf is a presigned URL of S3-backed data, as the Gemini extractor
// sends it, so the image does not go through the request; other data, or
// S3 data without a URL, is read and base64-encoded.
func MediaOf(ctx context.Context, data temp.Data, mimeType string, log *slog.Logger) (Media, error) {
	if s3data, ok := data.(temp.S3BackedData); ok {
		url, err := s3data.GetPresignedUrl(ctx)
		if err == nil {
			log.InfoContext(ctx, "tagging image by presigned url")
			return Media{Url: url, MimeType: mimeType}, nil
		}
		log.WarnContext(ctx, "tagging image: no presigned url, sending it inline", "error", err)
	}
	raw, err := data.ReadAll()
	if err != nil {
		return Media{}, fmt.Errorf("tagging: read image: %w", err)
	}
	return Media{Base64: base64.StdEncoding.EncodeToString(raw), MimeType: mimeType}, nil
}
