package kafka

import (
	"testing"

	v1 "github.com/fikohc/memelo/gen/proto/v1"
	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/google/uuid"
)

func TestToNewJob_Recompute(t *testing.T) {
	id, acct, meme := uuid.New(), uuid.New(), uuid.New()
	got, nj, err := toNewJob(&v1.StorageJobRequestEvent{
		JobId: id.String(), AccountId: acct.String(),
		Request: &v1.StorageJobRequestEvent_Recompute{Recompute: &v1.Recompute{
			MemeId:    meme.String(),
			MediaType: v1.MemeMediaType_MEME_MEDIA_TYPE_VIDEO,
			Options:   &v1.RecomputeOptions{ComputeExtractor: true, IncludeManualEdited: true},
		}},
	})
	if err != nil || got != id {
		t.Fatalf("toNewJob: id = %s, err = %v", got, err)
	}
	j := nj.Job
	p := j.Params.Recompute
	if j.Type != entity.JobTypeRecomputeItem || j.MediaType != entity.VideoMetadataType || !j.Reply || j.AccountId != acct ||
		p == nil || p.TargetImageId == nil || *p.TargetImageId != meme || !p.ComputeExtractor || !p.IncludeManualEdited || p.ComputeEmbedding {
		t.Fatalf("job = %+v, params = %+v", j, p)
	}
}

func TestToNewJob_RecomputeRejects(t *testing.T) {
	meme := uuid.NewString()
	cases := map[string]*v1.Recompute{
		"no option":  {MemeId: meme, MediaType: v1.MemeMediaType_MEME_MEDIA_TYPE_IMAGE, Options: &v1.RecomputeOptions{IncludeManualEdited: true}},
		"no options": {MemeId: meme, MediaType: v1.MemeMediaType_MEME_MEDIA_TYPE_IMAGE},
		"bad meme":   {MemeId: "x", MediaType: v1.MemeMediaType_MEME_MEDIA_TYPE_IMAGE, Options: &v1.RecomputeOptions{ComputeTags: true}},
		"no media":   {MemeId: meme, Options: &v1.RecomputeOptions{ComputeTags: true}},
	}
	for name, rc := range cases {
		t.Run(name, func(t *testing.T) {
			id := uuid.New()
			got, _, err := toNewJob(&v1.StorageJobRequestEvent{
				JobId: id.String(), AccountId: uuid.NewString(),
				Request: &v1.StorageJobRequestEvent_Recompute{Recompute: rc},
			})
			if err == nil || got != id {
				t.Fatalf("id = %s, err = %v: want an error answered to the job id", got, err)
			}
		})
	}
}

func TestFfmpegProbe_RoundTrip(t *testing.T) {
	ev, err := toFfmpegRequestEvent(&entity.JobRequest{Id: uuid.New(), Payload: entity.FfmpegRequest{Action: entity.FfmpegActionProbe, InputS3Path: "a.mp4"}}, 60)
	if err != nil || ev.GetProbe() == nil || ev.GetInputS3Path() != "a.mp4" {
		t.Fatalf("probe request = %v, %v", ev, err)
	}
	_, resp, ok, err := fromFfmpegResultEvent(&v1.FfmpegJobResultEvent{
		JobId: uuid.NewString(), State: v1.FfmpegJobState_FFMPEG_JOB_STATE_DONE,
		MediaInfo: &v1.MediaInfo{Width: 1920, Height: 1080},
	})
	if err != nil || !ok || resp.Width != 1920 || resp.Height != 1080 {
		t.Fatalf("probe result = %+v, ok = %v, err = %v", resp, ok, err)
	}
}
