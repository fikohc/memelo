package audd

import (
	"context"
	"fmt"
	"log/slog"

	auddsdk "github.com/AudDMusic/audd-go"
	"github.com/fikohc/memelo/common/temp"
	"github.com/fikohc/memelo/storage-service/conf"
	"github.com/fikohc/memelo/storage-service/ocr"
)

// AuddRecognizer recognizes songs with AudD's standard endpoint, which
// analyzes the first 12 seconds of the audio. AudD downloads the audio by
// its presigned URL, so the temp bucket must be reachable from AudD.
type AuddRecognizer struct {
	client  *auddsdk.Client
	cfg     *conf.AuddConfig
	slogger *slog.Logger
}

var _ ocr.MusicRecognizer = (*AuddRecognizer)(nil)

// NewAuddRecognizer builds the recognizer; without audd.api-token it is
// disabled.
func NewAuddRecognizer(cfg *conf.Config) ocr.MusicRecognizer {
	return newAuddRecognizer(cfg.Audd)
}

func newAuddRecognizer(cfg *conf.AuddConfig, opts ...auddsdk.Option) *AuddRecognizer {
	r := &AuddRecognizer{cfg: cfg, slogger: slog.With("service", "AuddRecognizer")}
	if cfg != nil && cfg.ApiToken != "" {
		r.client = auddsdk.NewClient(cfg.ApiToken, opts...)
	}
	return r
}

func (r *AuddRecognizer) Enabled() bool { return r.client != nil }

func (r *AuddRecognizer) Recognize(ctx context.Context, audio temp.S3BackedData) (*ocr.MusicRecognition, error) {
	if r.client == nil {
		return nil, fmt.Errorf("audd: not configured")
	}
	url, err := audio.GetPresignedUrl(ctx)
	if err != nil {
		return nil, fmt.Errorf("audd: presign audio: %w", err)
	}

	r.slogger.InfoContext(ctx, "Recognize start")
	rec, err := r.client.RecognizeContext(ctx, url, &auddsdk.RecognizeOptions{ReturnMetadata: r.cfg.Return})
	if err != nil {
		return nil, fmt.Errorf("audd: recognize: %w", err)
	}
	if rec == nil || !rec.IsPublicMatch() {
		r.slogger.InfoContext(ctx, "Recognize done: no match")
		return nil, nil
	}
	r.slogger.InfoContext(ctx, "Recognize done", "artist", rec.Artist, "title", rec.Title)
	return &ocr.MusicRecognition{
		Artist:   rec.Artist,
		Title:    rec.Title,
		Album:    rec.Album,
		SongLink: rec.SongLink,
	}, nil
}
