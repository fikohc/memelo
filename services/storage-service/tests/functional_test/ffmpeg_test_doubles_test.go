package functional_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fikohc/memelo/common/helper"
	commonservice "github.com/fikohc/memelo/common/service"
	"github.com/fikohc/memelo/common/temp"
	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/service/job"
)

// The functional test suite exercises the real video pipeline end to end, so
// it needs working ffmpeg actions for the job requests of the state machine
// (localFfmpegSender). ffmpeg-service is a separate Go module (its own
// go.mod), so it can't be imported here — these are trimmed, test-only
// local-exec reimplementations wired in via fx,
// assuming a real ffmpeg/ffprobe binary on the test machine (as CI already
// provides).

// localFfmpegSender plays ffmpeg-service for job requests: it runs the action
// locally and delivers the result to the engine, as the Kafka consumer would. Outputs are uploaded outside any job scope, so like real
// ffmpeg outputs they are not owned by the job.
type localFfmpegSender struct {
	tmp commonservice.TmpDataService
	// sent counts the requests by action, for assertions.
	mu   sync.Mutex
	sent map[entity.FfmpegAction]int
	// failing actions answer with a FAILED response.
	failing map[entity.FfmpegAction]bool
}

var _ job.RequestSender = (*localFfmpegSender)(nil)

func (s *localFfmpegSender) Send(_ context.Context, req *entity.JobRequest) error {
	s.mu.Lock()
	if s.sent == nil {
		s.sent = map[entity.FfmpegAction]int{}
	}
	s.sent[req.Payload.Action]++
	fail := s.failing[req.Payload.Action]
	s.mu.Unlock()

	payload, id := req.Payload, req.Id
	go func() {
		ctx := context.Background()
		resp, err := s.run(ctx, payload)
		if fail {
			resp, err = nil, fmt.Errorf("%s failed on purpose", payload.Action)
		}
		if err != nil {
			resp = &entity.FfmpegResponse{State: entity.FfmpegResponseFailed, Error: err.Error()}
		}
		if err := testEngine.HandleResponse(ctx, id, resp); err != nil {
			slog.Error("localFfmpegSender: deliver failed", "error", err)
		}
	}()
	return nil
}

func (s *localFfmpegSender) Sent(action entity.FfmpegAction) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sent[action]
}

func (s *localFfmpegSender) Fail(action entity.FfmpegAction) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failing == nil {
		s.failing = map[entity.FfmpegAction]bool{}
	}
	s.failing[action] = true
}

func (s *localFfmpegSender) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = nil
	s.failing = nil
}

func (s *localFfmpegSender) run(ctx context.Context, p entity.FfmpegRequest) (*entity.FfmpegResponse, error) {
	input, err := s.tmp.WrapExternalS3Path(ctx, p.InputS3Path)
	if err != nil {
		return nil, err
	}
	defer helper.QuietClose(input, slog.Default())

	switch p.Action {
	case entity.FfmpegActionConvertToMp4:
		out, err := localFfmpegVideo2Mp4{}.ConvertToMp4(ctx, input)
		if err != nil {
			return nil, err
		}
		path, err := s.upload(ctx, "video/mp4", out)
		return &entity.FfmpegResponse{State: entity.FfmpegResponseDone, OutputS3Path: path}, err
	case entity.FfmpegActionExtractThumbnail:
		out, err := localFfmpegFrameExtractor{}.ExtractOneFrame(ctx, input)
		if err != nil {
			return nil, err
		}
		path, err := s.upload(ctx, "image/jpeg", out)
		return &entity.FfmpegResponse{State: entity.FfmpegResponseDone, OutputS3Path: path}, err
	case entity.FfmpegActionExtractAudio:
		out, err := localExtractAudio(ctx, input)
		if err != nil || out == nil {
			// No audio stream: done without an output, as ffmpeg-service.
			return &entity.FfmpegResponse{State: entity.FfmpegResponseDone}, err
		}
		path, err := s.upload(ctx, "audio/mpeg", out)
		return &entity.FfmpegResponse{State: entity.FfmpegResponseDone, OutputS3Path: path}, err
	case entity.FfmpegActionProbe:
		w, h, err := localProbe(ctx, input)
		if err != nil {
			return nil, err
		}
		return &entity.FfmpegResponse{State: entity.FfmpegResponseDone, Width: w, Height: h}, nil
	case entity.FfmpegActionSliceVideo:
		slices, err := localSliceVideo(ctx, input, time.Duration(p.IntervalSeconds)*time.Second, time.Duration(p.OverlapSeconds)*time.Second)
		if err != nil {
			return nil, err
		}
		resp := &entity.FfmpegResponse{State: entity.FfmpegResponseDone}
		for _, sl := range slices {
			path, err := s.upload(ctx, "video/mp4", sl.Data)
			if err != nil {
				return nil, err
			}
			resp.Slices = append(resp.Slices, entity.JobSlice{Path: path, StartTime: sl.StartTime, EndTime: sl.EndTime})
		}
		return resp, nil
	default:
		return nil, fmt.Errorf("unknown action %q", p.Action)
	}
}

func (s *localFfmpegSender) upload(ctx context.Context, mime string, data temp.Data) (string, error) {
	defer helper.QuietClose(data, slog.Default())
	wrapped, err := s.tmp.WrapData(ctx, mime, data)
	if err != nil {
		return "", err
	}
	return wrapped.GetS3Path(ctx)
}

type localFfmpegVideo2Mp4 struct{}

func (localFfmpegVideo2Mp4) ConvertToMp4(ctx context.Context, video temp.Data) (temp.Data, error) {
	dir, err := os.MkdirTemp("", "test-video2mp4-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)

	inputPath := filepath.Join(dir, "input")
	if err := writeToFile(video, inputPath); err != nil {
		return nil, err
	}

	outputPath := filepath.Join(dir, "output.mp4")
	cmd := exec.CommandContext(ctx, "ffmpeg", "-i", inputPath, "-c:v", "libx264", "-c:a", "aac", "-movflags", "+faststart", outputPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("ffmpeg convert: %w\n%s", err, out)
	}
	return readFile(outputPath)
}

type localFfmpegFrameExtractor struct{}

func (localFfmpegFrameExtractor) ExtractOneFrame(ctx context.Context, video temp.Data) (temp.Data, error) {
	dir, err := os.MkdirTemp("", "test-video2thumb-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)

	inputPath := filepath.Join(dir, "input.mp4")
	if err := writeToFile(video, inputPath); err != nil {
		return nil, err
	}

	outputPath := filepath.Join(dir, "thumb.jpg")
	cmd := exec.CommandContext(ctx, "ffmpeg", "-i", inputPath, "-vframes", "1", "-f", "image2", outputPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("ffmpeg extract frame: %w\n%s", err, out)
	}
	return readFile(outputPath)
}

// localExtractAudio extracts the audio of a video as mp3; nil when the
// video has no audio stream.
func localExtractAudio(ctx context.Context, video temp.Data) (temp.Data, error) {
	dir, err := os.MkdirTemp("", "test-video2audio-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)

	inputPath := filepath.Join(dir, "input.mp4")
	if err := writeToFile(video, inputPath); err != nil {
		return nil, err
	}
	streams, err := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-select_streams", "a",
		"-show_entries", "stream=index", "-of", "csv=p=0", inputPath).Output()
	if err != nil {
		return nil, fmt.Errorf("ffprobe: %w", err)
	}
	if strings.TrimSpace(string(streams)) == "" {
		return nil, nil
	}

	outputPath := filepath.Join(dir, "output.mp3")
	cmd := exec.CommandContext(ctx, "ffmpeg", "-i", inputPath, "-vn", "-c:a", "libmp3lame", "-q:a", "2", outputPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("ffmpeg extract audio: %w\n%s", err, out)
	}
	return readFile(outputPath)
}

type localSlice struct {
	Data      temp.Data
	StartTime int
	EndTime   int
}

func localSliceVideo(ctx context.Context, video temp.Data, interval, overlap time.Duration) ([]localSlice, error) {
	if interval <= overlap {
		return nil, fmt.Errorf("interval (%s) must be greater than overlap (%s)", interval, overlap)
	}

	dir, err := os.MkdirTemp("", "test-videoslicer-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)

	inputPath := filepath.Join(dir, "input.mp4")
	if err := writeToFile(video, inputPath); err != nil {
		return nil, err
	}

	durOut, err := exec.CommandContext(ctx, "ffprobe", "-v", "error",
		"-show_entries", "format=duration", "-of", "default=noprint_wrappers=1:nokey=1", inputPath).Output()
	if err != nil {
		return nil, fmt.Errorf("ffprobe: %w", err)
	}
	var durSec float64
	if _, err := fmt.Sscanf(string(durOut), "%f", &durSec); err != nil {
		return nil, fmt.Errorf("parse duration: %w", err)
	}
	total := time.Duration(durSec * float64(time.Second))

	step := interval - overlap
	var slices []localSlice
	for start := time.Duration(0); start < total; start += step {
		end := start + interval
		if end > total {
			end = total
		}
		if (end-start) < overlap && start > 0 {
			break
		}
		segPath := filepath.Join(dir, fmt.Sprintf("segment_%05d.mp4", len(slices)))
		cmd := exec.CommandContext(ctx, "ffmpeg",
			"-ss", fmt.Sprintf("%f", start.Seconds()),
			"-i", inputPath,
			"-t", fmt.Sprintf("%f", interval.Seconds()),
			"-c", "copy", segPath)
		if out, err := cmd.CombinedOutput(); err != nil {
			for _, s := range slices {
				helper.QuietClose(s.Data, slog.Default())
			}
			return nil, fmt.Errorf("ffmpeg slice: %w\n%s", err, out)
		}
		data, err := readFile(segPath)
		if err != nil {
			return nil, err
		}
		slices = append(slices, localSlice{Data: data, StartTime: int(start.Seconds()), EndTime: int(end.Seconds())})
	}
	return slices, nil
}

// localProbe reads the size of the first video stream with ffprobe.
func localProbe(ctx context.Context, media temp.Data) (int, int, error) {
	dir, err := os.MkdirTemp("", "probe-*")
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	in := filepath.Join(dir, "input")
	if err := writeToFile(media, in); err != nil {
		return 0, 0, err
	}
	out, err := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-select_streams", "v:0",
		"-show_entries", "stream=width,height", "-of", "csv=p=0:s=x", in).Output()
	if err != nil {
		return 0, 0, fmt.Errorf("ffprobe: %w", err)
	}
	var w, h int
	if _, err := fmt.Sscanf(strings.TrimSpace(string(out)), "%dx%d", &w, &h); err != nil {
		return 0, 0, fmt.Errorf("parse ffprobe output %q: %w", out, err)
	}
	return w, h, nil
}

func writeToFile(video temp.Data, path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()

	r, err := video.Reader()
	if err != nil {
		return err
	}
	defer r.Close()

	_, err = io.Copy(f, r)
	return err
}

func readFile(path string) (temp.Data, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return temp.DataTemp(f)
}
