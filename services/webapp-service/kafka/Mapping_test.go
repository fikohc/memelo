package kafka

import (
	"testing"

	v1 "github.com/fikohc/memelo/gen/proto/v1"
	"github.com/fikohc/memelo/webapp/entity"
	"github.com/google/uuid"
)

func TestToStorageRequest_CreateMeme(t *testing.T) {
	req := uuid.New()
	j := &entity.Job{Type: entity.JobTypeCreateMeme, MediaType: entity.MediaTypeVideo, AccountId: uuid.New(), InputS3Path: "uploads/a.mp4", RequestId: &req}
	ev, err := toStorageRequest(j)
	if err != nil {
		t.Fatal(err)
	}
	c := ev.GetCreateMeme()
	if ev.GetJobId() != req.String() || ev.GetAccountId() != j.AccountId.String() || c == nil ||
		c.GetMediaType() != v1.MemeMediaType_MEME_MEDIA_TYPE_VIDEO || c.GetInputS3Path() != "uploads/a.mp4" {
		t.Errorf("unexpected request %v", ev)
	}
}

func TestToStorageRequest_UpdateMedia(t *testing.T) {
	req, meme := uuid.New(), uuid.New()
	j := &entity.Job{Type: entity.JobTypeUpdateMedia, MediaType: entity.MediaTypeImage, AccountId: uuid.New(),
		InputS3Path: "uploads/t.jpg", Field: entity.MediaFieldThumbnail, MemeId: &meme, RequestId: &req}
	ev, err := toStorageRequest(j)
	if err != nil {
		t.Fatal(err)
	}
	u := ev.GetUpdateMedia()
	if u == nil || u.GetMemeId() != meme.String() || u.GetField() != v1.MemeMediaField_MEME_MEDIA_FIELD_THUMBNAIL ||
		u.GetMediaType() != v1.MemeMediaType_MEME_MEDIA_TYPE_IMAGE || u.GetInputS3Path() != "uploads/t.jpg" {
		t.Errorf("unexpected request %v", ev)
	}
}

func TestToStorageRequest_Recompute(t *testing.T) {
	req, meme := uuid.New(), uuid.New()
	j := &entity.Job{Type: entity.JobTypeRecompute, MediaType: entity.MediaTypeVideo, AccountId: uuid.New(), MemeId: &meme, RequestId: &req}
	ev, err := toStorageRequest(j)
	if err != nil {
		t.Fatal(err)
	}
	r := ev.GetRecompute()
	if r == nil || r.GetMemeId() != meme.String() || r.GetMediaType() != v1.MemeMediaType_MEME_MEDIA_TYPE_VIDEO {
		t.Fatalf("unexpected request %v", ev)
	}
	o := r.GetOptions()
	if !o.GetComputeExtractor() || !o.GetComputeEmbedding() || !o.GetUpdateStorageItems() || !o.GetComputeTags() || !o.GetIncludeManualEdited() {
		t.Errorf("options = %v, want extractor, embedding, storage items and edited memes", o)
	}
}

func TestToStorageRequest_Rejects(t *testing.T) {
	req := uuid.New()
	cases := map[string]*entity.Job{
		"no request":          {Type: entity.JobTypeCreateMeme, MediaType: entity.MediaTypeImage},
		"bad media":           {Type: entity.JobTypeCreateMeme, MediaType: "gif", RequestId: &req},
		"bad type":            {Type: "rename", MediaType: entity.MediaTypeImage, RequestId: &req},
		"recompute, no meme":  {Type: entity.JobTypeRecompute, MediaType: entity.MediaTypeImage, RequestId: &req},
		"update without meme": {Type: entity.JobTypeUpdateMedia, MediaType: entity.MediaTypeImage, Field: entity.MediaFieldOriginal, RequestId: &req},
		"update bad field":    {Type: entity.JobTypeUpdateMedia, MediaType: entity.MediaTypeImage, Field: "audio", MemeId: &req, RequestId: &req},
	}
	for name, j := range cases {
		if _, err := toStorageRequest(j); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestFromStorageResult(t *testing.T) {
	id, meme := uuid.New(), uuid.New()
	m, e := meme.String(), "e"
	cases := []struct {
		state v1.StorageJobState
		want  entity.ResponseState
	}{
		{v1.StorageJobState_STORAGE_JOB_STATE_DONE, entity.ResponseStateDone},
		{v1.StorageJobState_STORAGE_JOB_STATE_DUPLICATE, entity.ResponseStateDuplicate},
		{v1.StorageJobState_STORAGE_JOB_STATE_FAILED, entity.ResponseStateFailed},
	}
	for _, c := range cases {
		got, resp, ok, err := fromStorageResult(&v1.StorageJobResultEvent{JobId: id.String(), State: c.state, MemeId: &m, Error: &e})
		if err != nil || !ok || got != id || resp.State != c.want || resp.MemeId == nil || *resp.MemeId != meme || resp.Error != "e" {
			t.Errorf("%s: %v %v %v %v", c.state, got, resp, ok, err)
		}
	}
	if _, _, ok, err := fromStorageResult(&v1.StorageJobResultEvent{JobId: id.String()}); ok || err != nil {
		t.Errorf("unspecified state: ok=%v err=%v; want ignored", ok, err)
	}
	if _, _, _, err := fromStorageResult(&v1.StorageJobResultEvent{JobId: "x"}); err == nil {
		t.Error("invalid job id must fail")
	}
	bad := "y"
	if _, _, _, err := fromStorageResult(&v1.StorageJobResultEvent{JobId: id.String(), State: v1.StorageJobState_STORAGE_JOB_STATE_DONE, MemeId: &bad}); err == nil {
		t.Error("invalid meme id must fail")
	}
}
