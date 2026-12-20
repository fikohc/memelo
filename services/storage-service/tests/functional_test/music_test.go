package functional_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"testing"

	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/ocr"
)

// TestCreateVideoJob_Music_RecognizedOnEvenlyPickedSlices: the LLM hears
// music in every slice; the audio of two of them (max-slices default),
// the first and the last, goes to the recognizer, and its song replaces
// the LLM's audio track.
func TestCreateVideoJob_Music_RecognizedOnEvenlyPickedSlices(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	acct := accountID("ac001")
	testMockEx.SetResult(&ocr.MediaExtractResult{Caption: "mock caption", AudioTrack: "llm guess", HasMusic: true})
	testMusic.SetSong(&ocr.MusicRecognition{Artist: "Mock Artist", Title: "Mock Song"})

	// 40s at a 15s interval with 2s overlap: at least three slices.
	resp, err := testClient().CreateVideoFromBytes(ctx, acct, mp4WithAudio(t, 40))
	if err != nil {
		t.Fatalf("create video: %v", err)
	}
	if got := resp.GetResult().GetAudioTrack(); got != "Mock Artist - Mock Song" {
		t.Fatalf("audio track = %q, want the recognized song", got)
	}

	j := waitCleaned(t, createJobOf(t, resp.GetResult().GetId()))
	if len(j.Data.Slices) < 3 {
		t.Fatalf("slices = %d, want at least 3", len(j.Data.Slices))
	}
	if n := testFfmpeg.Sent(entity.FfmpegActionExtractAudio); n != 2 {
		t.Errorf("extract_audio sent %d times, want 2", n)
	}
	if n := testMusic.CallCount(); n != 2 {
		t.Errorf("recognizer called %d times, want 2", n)
	}
	last := len(j.Data.Slices) - 1
	for i, sl := range j.Data.Slices {
		if picked := i == 0 || i == last; picked != (sl.AudioPath != "") {
			t.Errorf("slice %d audio = %q, want audio only for the first and the last slice", i, sl.AudioPath)
		}
	}
	got := requestStates(t, j.Id)
	for _, kind := range []string{"audio-0", fmt.Sprintf("audio-%d", last)} {
		if len(got[kind]) != 1 || got[kind][0] != string(entity.JobRequestApplied) {
			t.Errorf("%s requests = %v, want one applied", kind, got[kind])
		}
	}
	for _, r := range j.Data.ResultPerVideoSlices {
		want := "llm guess"
		if r.SliceNumber == 0 || r.SliceNumber == j.Data.Slices[last].Number {
			want = "Mock Artist - Mock Song"
		}
		if r.Result.AudioTrack != want || !r.Result.HasMusic {
			t.Errorf("slice %d result = %+v, want audio track %q with music", r.SliceNumber, r.Result, want)
		}
	}
}

// TestCreateVideoJob_NoMusic_NotRecognized: without music no audio is
// extracted and the LLM's audio track stays.
func TestCreateVideoJob_NoMusic_NotRecognized(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	acct := accountID("ac002")
	testMockEx.SetResult(&ocr.MediaExtractResult{Caption: "mock caption", AudioTrack: "llm guess"})
	testMusic.SetSong(&ocr.MusicRecognition{Artist: "Mock Artist", Title: "Mock Song"})

	resp, err := testClient().CreateVideoFromBytes(ctx, acct, mp4WithAudio(t, 5))
	if err != nil {
		t.Fatalf("create video: %v", err)
	}
	if got := resp.GetResult().GetAudioTrack(); got != "llm guess" {
		t.Fatalf("audio track = %q, want the LLM's", got)
	}
	if n := testFfmpeg.Sent(entity.FfmpegActionExtractAudio); n != 0 {
		t.Errorf("extract_audio sent %d times, want 0", n)
	}
	if n := testMusic.CallCount(); n != 0 {
		t.Errorf("recognizer called %d times, want 0", n)
	}
}

// TestCreateVideoJob_MusicWithoutAudioStream_Skipped: the LLM hears music
// in a video without audio; ffmpeg finds no audio, nothing is recognized,
// and the job still succeeds.
func TestCreateVideoJob_MusicWithoutAudioStream_Skipped(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	acct := accountID("ac003")
	testMockEx.SetResult(&ocr.MediaExtractResult{Caption: "mock caption", AudioTrack: "llm guess", HasMusic: true})
	testMusic.SetSong(&ocr.MusicRecognition{Artist: "Mock Artist", Title: "Mock Song"})

	resp, err := testClient().CreateVideoFromBytes(ctx, acct, minimalMP4(t, 3))
	if err != nil {
		t.Fatalf("create video: %v", err)
	}
	if got := resp.GetResult().GetAudioTrack(); got != "llm guess" {
		t.Fatalf("audio track = %q, want the LLM's", got)
	}
	if n := testFfmpeg.Sent(entity.FfmpegActionExtractAudio); n == 0 {
		t.Error("extract_audio not sent")
	}
	if n := testMusic.CallCount(); n != 0 {
		t.Errorf("recognizer called %d times, want 0", n)
	}
}

// TestCreateVideoJob_RecognizerDisabled_NoAudioExtracted: without an AudD
// token the music statuses are skipped.
func TestCreateVideoJob_RecognizerDisabled_NoAudioExtracted(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	acct := accountID("ac004")
	testMockEx.SetResult(&ocr.MediaExtractResult{Caption: "mock caption", AudioTrack: "llm guess", HasMusic: true})
	testMusic.SetEnabled(false)

	resp, err := testClient().CreateVideoFromBytes(ctx, acct, mp4WithAudio(t, 5))
	if err != nil {
		t.Fatalf("create video: %v", err)
	}
	if got := resp.GetResult().GetAudioTrack(); got != "llm guess" {
		t.Fatalf("audio track = %q, want the LLM's", got)
	}
	if n := testFfmpeg.Sent(entity.FfmpegActionExtractAudio); n != 0 {
		t.Errorf("extract_audio sent %d times, want 0", n)
	}
}

// mp4WithAudio makes a small video with a sine audio track, a keyframe per
// second so it can be sliced anywhere.
func mp4WithAudio(t *testing.T, seconds int) []byte {
	t.Helper()
	f, err := os.CreateTemp("", "test-video-audio-*.mp4")
	if err != nil {
		t.Fatalf("mp4WithAudio: %v", err)
	}
	f.Close()
	t.Cleanup(func() { _ = os.Remove(f.Name()) })

	cmd := exec.Command("ffmpeg",
		"-f", "lavfi", "-i", fmt.Sprintf("color=c=0x336699:s=16x16:r=1:d=%d", seconds),
		"-f", "lavfi", "-i", fmt.Sprintf("sine=frequency=440:duration=%d", seconds),
		"-c:v", "libx264", "-g", "1", "-c:a", "aac",
		"-t", fmt.Sprint(seconds), "-y", "-loglevel", "quiet", f.Name())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("mp4WithAudio: ffmpeg: %v\n%s", err, out)
	}
	data, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatalf("mp4WithAudio: %v", err)
	}
	return data
}
