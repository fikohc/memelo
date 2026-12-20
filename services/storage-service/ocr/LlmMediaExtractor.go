package ocr

import (
	"context"

	"github.com/fikohc/memelo/common/temp"
)

type MediaExtractResult struct {
	OnScreenText    string
	AudioTranscript string
	AudioTrack      string
	Caption         string
	// HasMusic: the media has music (video and audio only). A video with
	// music is sent to the MusicRecognizer.
	HasMusic bool
}

// ToolKind selects the properties of the extraction tool sent to the LLM.
type ToolKind int

const (
	// ToolKindImage is also used to combine video slice results.
	ToolKindImage ToolKind = iota
	// ToolKindVideo adds has_music.
	ToolKindVideo
	// ToolKindAudio has no on_screen_text and adds has_music.
	ToolKindAudio
)

func (k ToolKind) HasOnScreenText() bool { return k != ToolKindAudio }
func (k ToolKind) HasMusicFlag() bool    { return k != ToolKindImage }

type LlmMediaExtractor interface {
	ProcessImage(ctx context.Context, data temp.Data) (*MediaExtractResult, error)
	ProcessVideo(ctx context.Context, data temp.Data) (*MediaExtractResult, error)
	ProcessAudio(ctx context.Context, data temp.Data) (*MediaExtractResult, error)
	CombineResults(ctx context.Context, results []MediaExtractResult) (*MediaExtractResult, error)
	CheckDuplicate(ctx context.Context, a temp.Data, b temp.Data) (bool, error)
}
