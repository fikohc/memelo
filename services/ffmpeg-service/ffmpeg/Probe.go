package ffmpeg

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"

	"github.com/fikohc/memelo/common/helper"
	"github.com/fikohc/memelo/common/temp"
	"github.com/fikohc/memelo/ffmpeg-service/conf"
)

// MediaInfo is the size of the first video stream of a media file, and its
// duration (0 if unknown).
type MediaInfo struct {
	Width           int
	Height          int
	DurationSeconds float64
}

// Probe reads the size and duration of a media file with ffprobe.
func Probe(ctx context.Context, cfg *conf.FfmpegConfig, media temp.Data, slogger *slog.Logger) (MediaInfo, error) {
	slogger.InfoContext(ctx, "Probe: start")

	dir, err := os.MkdirTemp("", "probe-*")
	if err != nil {
		return MediaInfo{}, fmt.Errorf("Probe: create temp dir: %w", err)
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			slogger.WarnContext(ctx, "Probe: remove temp dir failed", "error", err)
		}
	}()

	inputPath := filepath.Join(dir, "input")
	if err := writeInput(media, inputPath, slogger); err != nil {
		return MediaInfo{}, fmt.Errorf("Probe: %w", err)
	}

	binary := cfg.FfprobeBinary
	if binary == "" {
		binary = "ffprobe"
	}
	cmd := exec.CommandContext(ctx, binary,
		"-v", "error",
		"-select_streams", "v:0",
		"-show_entries", "stream=width,height:format=duration",
		"-of", "json",
		inputPath,
	)
	out, err := cmd.Output()
	if err != nil {
		return MediaInfo{}, fmt.Errorf("Probe: ffprobe failed: %w", err)
	}
	info, err := parseProbe(out)
	if err != nil {
		return MediaInfo{}, fmt.Errorf("Probe: %w", err)
	}
	slogger.InfoContext(ctx, "Probe: done", "width", info.Width, "height", info.Height, "duration", info.DurationSeconds)
	return info, nil
}

func parseProbe(out []byte) (MediaInfo, error) {
	var parsed struct {
		Streams []struct {
			Width  int `json:"width"`
			Height int `json:"height"`
		} `json:"streams"`
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		return MediaInfo{}, fmt.Errorf("parse ffprobe output: %w", err)
	}
	if len(parsed.Streams) == 0 || parsed.Streams[0].Width <= 0 || parsed.Streams[0].Height <= 0 {
		return MediaInfo{}, fmt.Errorf("no video stream with a size")
	}
	info := MediaInfo{Width: parsed.Streams[0].Width, Height: parsed.Streams[0].Height}
	if parsed.Format.Duration != "" {
		if d, err := strconv.ParseFloat(parsed.Format.Duration, 64); err == nil {
			info.DurationSeconds = d
		}
	}
	return info, nil
}

// writeInput copies media to a local file for ffmpeg tools to read.
func writeInput(media temp.Data, path string, slogger *slog.Logger) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("create input file: %w", err)
	}
	r, err := media.Reader()
	if err != nil {
		helper.QuietClose(f, slogger)
		return fmt.Errorf("get reader: %w", err)
	}
	_, err = io.Copy(f, r)
	helper.QuietClose(r, slogger)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("write input: %w", err)
	}
	return nil
}
