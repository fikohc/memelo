package ocr

import (
	"context"

	"github.com/fikohc/memelo/common/temp"
)

// MusicRecognition is a song recognized in an audio fragment.
type MusicRecognition struct {
	Artist   string
	Title    string
	Album    string
	SongLink string
}

// Name is "Artist - Title", or the part that is set.
func (m MusicRecognition) Name() string {
	switch {
	case m.Artist == "":
		return m.Title
	case m.Title == "":
		return m.Artist
	}
	return m.Artist + " - " + m.Title
}

// MusicRecognizer recognizes songs in audio fragments.
type MusicRecognizer interface {
	// Enabled is false when the recognizer is not configured; the music
	// recognition statuses are then skipped.
	Enabled() bool
	// Recognize returns nil, nil when no song matched.
	Recognize(ctx context.Context, audio temp.S3BackedData) (*MusicRecognition, error)
}
