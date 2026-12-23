package ffmpeg

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/fikohc/memelo/common/temp"
	"github.com/fikohc/memelo/ffmpeg-service/conf"
)

func testCfg() *conf.FfmpegConfig {
	return &conf.FfmpegConfig{FfmpegBinary: "ffmpeg", FfprobeBinary: "ffprobe"}
}

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
}

// minimalVideo generates a tiny H.264 raw MPEG-TS video of the given duration
// (in whole seconds) so tests don't depend on any fixture files.
func minimalVideo(t *testing.T, durationSec int) temp.Data {
	t.Helper()

	f, err := os.CreateTemp("", "test-video-*.mp4")
	if err != nil {
		t.Fatalf("minimalVideo: create temp file: %v", err)
	}
	f.Close()
	t.Cleanup(func() { _ = os.Remove(f.Name()) })

	cmd := exec.Command("ffmpeg",
		"-f", "lavfi", "-i", fmt.Sprintf("color=c=0x336699:s=32x32:r=2:d=%d", durationSec),
		// force every frame to be a keyframe so downstream "-c copy" slicing can seek/cut freely
		"-c:v", "libx264", "-g", "1", "-keyint_min", "1",
		"-t", fmt.Sprintf("%d", durationSec), "-y", "-loglevel", "quiet",
		f.Name(),
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("minimalVideo: ffmpeg: %v\n%s", err, out)
	}

	data, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatalf("minimalVideo: read: %v", err)
	}
	return temp.DataBytes(data)
}

func TestConvertToMp4(t *testing.T) {
	video := minimalVideo(t, 1)
	defer video.Close()

	out, err := ConvertToMp4(context.Background(), testCfg(), video, testLogger())
	if err != nil {
		t.Fatalf("ConvertToMp4: %v", err)
	}
	defer out.Close()

	size, err := out.Size()
	if err != nil {
		t.Fatalf("Size: %v", err)
	}
	if size == 0 {
		t.Fatal("ConvertToMp4 produced an empty file")
	}
}

func TestExtractOneFrame(t *testing.T) {
	video := minimalVideo(t, 1)
	defer video.Close()

	frame, err := ExtractOneFrame(context.Background(), testCfg(), video, testLogger())
	if err != nil {
		t.Fatalf("ExtractOneFrame: %v", err)
	}
	defer frame.Close()

	data, err := frame.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if len(data) == 0 {
		t.Fatal("ExtractOneFrame produced an empty file")
	}
	// JPEG magic bytes.
	if data[0] != 0xFF || data[1] != 0xD8 {
		t.Fatalf("ExtractOneFrame did not produce a JPEG, got magic bytes %x %x", data[0], data[1])
	}
}

func TestSliceVideoWithOverlap(t *testing.T) {
	video := minimalVideo(t, 6)
	defer video.Close()

	slices, err := SliceVideoWithOverlap(context.Background(), testCfg(), video, 3*time.Second, 1*time.Second, testLogger())
	if err != nil {
		t.Fatalf("SliceVideoWithOverlap: %v", err)
	}
	defer closeAll(slices)

	if len(slices) == 0 {
		t.Fatal("SliceVideoWithOverlap produced no slices")
	}
	for i, s := range slices {
		if s.EndTime <= s.StartTime {
			t.Errorf("slice %d: end (%d) <= start (%d)", i, s.EndTime, s.StartTime)
		}
		size, err := s.Data.Size()
		if err != nil || size == 0 {
			t.Errorf("slice %d: empty or unreadable (size=%d, err=%v)", i, size, err)
		}
	}
}

func TestSliceVideoWithOverlap_InvalidIntervalOverlap(t *testing.T) {
	video := minimalVideo(t, 2)
	defer video.Close()

	_, err := SliceVideoWithOverlap(context.Background(), testCfg(), video, 1*time.Second, 1*time.Second, testLogger())
	if err == nil {
		t.Fatal("expected error when interval <= overlap")
	}
}

// minimalVideoWithAudio is minimalVideo with a sine audio track.
func minimalVideoWithAudio(t *testing.T, durationSec int) temp.Data {
	t.Helper()

	f, err := os.CreateTemp("", "test-video-audio-*.mp4")
	if err != nil {
		t.Fatalf("minimalVideoWithAudio: create temp file: %v", err)
	}
	f.Close()
	t.Cleanup(func() { _ = os.Remove(f.Name()) })

	cmd := exec.Command("ffmpeg",
		"-f", "lavfi", "-i", fmt.Sprintf("color=c=0x336699:s=32x32:r=2:d=%d", durationSec),
		"-f", "lavfi", "-i", fmt.Sprintf("sine=frequency=440:duration=%d", durationSec),
		"-c:v", "libx264", "-c:a", "aac",
		"-t", fmt.Sprintf("%d", durationSec), "-y", "-loglevel", "quiet",
		f.Name(),
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("minimalVideoWithAudio: ffmpeg: %v\n%s", err, out)
	}

	data, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatalf("minimalVideoWithAudio: read: %v", err)
	}
	return temp.DataBytes(data)
}

func TestExtractAudio(t *testing.T) {
	video := minimalVideoWithAudio(t, 1)
	defer video.Close()

	audio, err := ExtractAudio(context.Background(), testCfg(), video, testLogger())
	if err != nil {
		t.Fatalf("ExtractAudio: %v", err)
	}
	if audio == nil {
		t.Fatal("ExtractAudio returned no audio for a video with an audio track")
	}
	defer audio.Close()

	data, err := audio.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	// An mp3 starts with an ID3 tag or a frame sync.
	if len(data) < 3 || !(string(data[:3]) == "ID3" || (data[0] == 0xFF && data[1]&0xE0 == 0xE0)) {
		t.Fatalf("ExtractAudio did not produce an mp3, got %d bytes", len(data))
	}
}

func TestExtractAudio_NoAudioStream(t *testing.T) {
	video := minimalVideo(t, 1)
	defer video.Close()

	audio, err := ExtractAudio(context.Background(), testCfg(), video, testLogger())
	if err != nil {
		t.Fatalf("ExtractAudio: %v", err)
	}
	if audio != nil {
		audio.Close()
		t.Fatal("ExtractAudio returned audio for a video without an audio track")
	}
}

func TestProbe(t *testing.T) {
	video := minimalVideo(t, 2)
	defer video.Close()

	info, err := Probe(context.Background(), testCfg(), video, testLogger())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if info.Width != 32 || info.Height != 32 {
		t.Fatalf("size = %dx%d, want 32x32", info.Width, info.Height)
	}
	if info.DurationSeconds < 1.5 || info.DurationSeconds > 2.5 {
		t.Fatalf("duration = %v, want about 2s", info.DurationSeconds)
	}
}

func TestProbe_NotMedia(t *testing.T) {
	if _, err := Probe(context.Background(), testCfg(), temp.DataBytes([]byte("not a video")), testLogger()); err == nil {
		t.Fatal("Probe of a non-media file: want an error")
	}
}

func TestParseProbe(t *testing.T) {
	info, err := parseProbe([]byte(`{"streams":[{"width":1280,"height":720}],"format":{"duration":"3.500000"}}`))
	if err != nil || info.Width != 1280 || info.Height != 720 || info.DurationSeconds != 3.5 {
		t.Fatalf("parseProbe = %+v, %v", info, err)
	}
	if _, err := parseProbe([]byte(`{"streams":[],"format":{}}`)); err == nil {
		t.Fatal("parseProbe without a video stream: want an error")
	}
}
