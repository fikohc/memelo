package ffmpeg

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/fikohc/memelo/common/helper"
	"github.com/fikohc/memelo/common/temp"
	"github.com/fikohc/memelo/ffmpeg-service/conf"
)

// ExtractAudio extracts the audio track of a video as mp3. It returns nil,
// nil when the video has no audio stream.
func ExtractAudio(ctx context.Context, cfg *conf.FfmpegConfig, video temp.Data, slogger *slog.Logger) (temp.Data, error) {
	slogger.InfoContext(ctx, "ExtractAudio: start")

	dir, err := os.MkdirTemp("", "video2audio-*")
	if err != nil {
		return nil, fmt.Errorf("ExtractAudio: create temp dir: %w", err)
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			slogger.WarnContext(ctx, "ExtractAudio: remove temp dir failed", "error", err)
		}
	}()

	ffmpegInputPath := filepath.Join(dir, "input")
	ffmpegInputFile, err := os.OpenFile(ffmpegInputPath, os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return nil, fmt.Errorf("ExtractAudio: create input file: %w", err)
	}

	videoInputReader, err := video.Reader()
	if err != nil {
		helper.QuietClose(ffmpegInputFile, slogger)
		return nil, fmt.Errorf("ExtractAudio: get reader: %w", err)
	}

	_, err = io.Copy(ffmpegInputFile, videoInputReader)
	helper.QuietClose(videoInputReader, slogger)
	helper.QuietClose(ffmpegInputFile, slogger)
	if err != nil {
		return nil, fmt.Errorf("ExtractAudio: write input: %w", err)
	}

	hasAudio, err := hasAudioStream(ctx, cfg, ffmpegInputPath)
	if err != nil {
		return nil, fmt.Errorf("ExtractAudio: %w", err)
	}
	if !hasAudio {
		slogger.InfoContext(ctx, "ExtractAudio: no audio stream")
		return nil, nil
	}

	outputPath := filepath.Join(dir, "output.mp3")
	cmd := buildCmd(ctx, cfg,
		"-i", ffmpegInputPath,
		"-vn",
		"-c:a", "libmp3lame",
		"-q:a", "2",
		outputPath,
	)
	slogger.InfoContext(ctx, "ExtractAudio: running ffmpeg", "cmd", cmd.String())
	out, err := cmd.CombinedOutput()
	if out != nil {
		slogger.DebugContext(ctx, "ExtractAudio: ffmpeg output", "output", string(out))
	}
	if err != nil {
		return nil, fmt.Errorf("ExtractAudio: ffmpeg failed: %w\n%s", err, out)
	}

	outputFile, err := os.Open(outputPath)
	if err != nil {
		return nil, fmt.Errorf("ExtractAudio: open output: %w", err)
	}
	defer helper.QuietClose(outputFile, slogger)

	data, err := temp.DataTemp(outputFile)
	if err != nil {
		return nil, fmt.Errorf("ExtractAudio: read output: %w", err)
	}

	slogger.InfoContext(ctx, "ExtractAudio: done")
	return data, nil
}

func hasAudioStream(ctx context.Context, cfg *conf.FfmpegConfig, inputPath string) (bool, error) {
	binary := cfg.FfprobeBinary
	if binary == "" {
		binary = "ffprobe"
	}
	cmd := exec.CommandContext(ctx, binary,
		"-v", "error",
		"-select_streams", "a",
		"-show_entries", "stream=index",
		"-of", "csv=p=0",
		inputPath,
	)
	out, err := cmd.Output()
	if err != nil {
		return false, fmt.Errorf("ffprobe failed: %w", err)
	}
	return strings.TrimSpace(string(out)) != "", nil
}
