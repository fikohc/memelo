package functional_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	commonservice "github.com/fikohc/memelo/common/service"
	"os"
	"os/exec"
	"strings"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/fikohc/memelo/gen/proto/v1"
	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/google/uuid"
)

// assertUpdateJobCleaned checks that an update_media job owned only temp
// intermediates, all deleted, and left the meme's two objects in place.
func assertUpdateJobCleaned(t *testing.T, accountId, memeId uuid.UUID) {
	t.Helper()
	var id uuid.UUID
	err := testDb.QueryRow(`SELECT id FROM job WHERE type = 'update_media' AND account_id = $1 ORDER BY created_at DESC LIMIT 1`, accountId).Scan(&id)
	if err != nil {
		t.Fatalf("find update job: %v", err)
	}
	j := waitCleaned(t, id)
	if j.Status != entity.JobStatusDone {
		t.Fatalf("update job = %s %q, want done", j.Status, j.Error)
	}
	for key, state := range ledger(t, id) {
		if strings.HasPrefix(key, "media:") || state != string(entity.JobObjectDeleted) {
			t.Errorf("ledger %s is %s, want only deleted temp objects", key, state)
		}
	}
	if left := objectsUnder(t, testTempBucket, commonservice.JobObjectPath(id, "")); len(left) != 0 {
		t.Errorf("temp objects of the update job left: %v", left)
	}
	if kept := objectsUnder(t, testMediaBucket, j.Data.S3Id.String()+"/"); len(kept) != 2 {
		t.Errorf("media objects of meme %s = %v, want original and thumbnail", memeId, kept)
	}
}

func TestUpdateMediaJob_ImageOriginal(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	c := testClient()
	acct := accountID("ab02")

	created, err := c.CreateMemeFromBytes(ctx, acct, minimalJPEG(1))
	if err != nil {
		t.Fatalf("create meme: %v", err)
	}
	id := created.GetResult().GetId()
	beforeOriginal := fetchURL(t, created.GetResult().GetMediaOriginal().GetUrl())
	beforeThumb := fetchURL(t, created.GetResult().GetImageThumbnail().GetUrl())
	testMockEx.Reset()

	updated, err := c.UpdateMediaFromBytes(ctx, acct, id, entity.ImageMetadataType, entity.MediaFieldOriginal, minimalJPEG(2))
	if err != nil {
		t.Fatalf("update original: %v", err)
	}

	if bytes.Equal(beforeOriginal, fetchURL(t, updated.GetMediaOriginal().GetUrl())) {
		t.Error("expected original content to change after media update")
	}
	if !bytes.Equal(beforeThumb, fetchURL(t, updated.GetImageThumbnail().GetUrl())) {
		t.Error("expected thumbnail to be unchanged when only original is updated")
	}
	if n := testMockEx.CallCount(); n != 0 {
		t.Errorf("LLM extractor must not be called during media update, got %d calls", n)
	}
	assertUpdateJobCleaned(t, uuid.MustParse(acct), uuid.MustParse(id))
}

func TestUpdateMediaJob_ImageThumbnail(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	c := testClient()
	acct := accountID("ab003")

	created, err := c.CreateMemeFromBytes(ctx, acct, minimalJPEG(1))
	if err != nil {
		t.Fatalf("create meme: %v", err)
	}
	id := created.GetResult().GetId()
	beforeThumb := fetchURL(t, created.GetResult().GetImageThumbnail().GetUrl())
	beforeOriginal := fetchURL(t, created.GetResult().GetMediaOriginal().GetUrl())

	updated, err := c.UpdateMediaFromBytes(ctx, acct, id, entity.ImageMetadataType, entity.MediaFieldThumbnail, minimalJPEG(3))
	if err != nil {
		t.Fatalf("update thumbnail: %v", err)
	}

	if bytes.Equal(beforeThumb, fetchURL(t, updated.GetImageThumbnail().GetUrl())) {
		t.Error("expected thumbnail content to change after thumbnail update")
	}
	if !bytes.Equal(beforeOriginal, fetchURL(t, updated.GetMediaOriginal().GetUrl())) {
		t.Error("expected original to be unchanged when only thumbnail is updated")
	}
	assertUpdateJobCleaned(t, uuid.MustParse(acct), uuid.MustParse(id))
}

func TestUpdateMediaJob_VideoOriginal_ConvertedAndSizedByFfmpeg(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	c := testClient()
	acct := accountID("ab004")

	created, err := c.CreateVideoFromBytes(ctx, acct, minimalMP4(t, 1))
	if err != nil {
		t.Fatalf("create video: %v", err)
	}
	id := created.GetResult().GetId()
	beforeOriginal := fetchURL(t, created.GetResult().GetMediaOriginal().GetUrl())
	beforeThumb := fetchURL(t, created.GetResult().GetImageThumbnail().GetUrl())
	testFfmpeg.Reset()

	updated, err := c.UpdateMediaFromBytes(ctx, acct, id, entity.VideoMetadataType, entity.MediaFieldOriginal, sizedMP4(t, 1, 16, 8))
	if err != nil {
		t.Fatalf("update video original: %v", err)
	}

	if n := testFfmpeg.Sent(entity.FfmpegActionConvertToMp4); n != 1 {
		t.Errorf("convert sent %d times, want 1", n)
	}
	if n := testFfmpeg.Sent(entity.FfmpegActionExtractThumbnail); n != 1 {
		t.Errorf("frame for the size sent %d times, want 1", n)
	}
	if n := testFfmpeg.Sent(entity.FfmpegActionSliceVideo); n != 0 {
		t.Errorf("slice sent %d times, want none", n)
	}
	if bytes.Equal(beforeOriginal, fetchURL(t, updated.GetMediaOriginal().GetUrl())) {
		t.Error("expected original content to change after media update")
	}
	if !bytes.Equal(beforeThumb, fetchURL(t, updated.GetImageThumbnail().GetUrl())) {
		t.Error("expected thumbnail to be unchanged when only original is updated")
	}
	if o := updated.GetMediaOriginal(); o.GetImageWidth() != 16 || o.GetImageHeight() != 8 {
		t.Errorf("original size = %dx%d, want 16x8 from the new video", o.GetImageWidth(), o.GetImageHeight())
	}
	assertUpdateJobCleaned(t, uuid.MustParse(acct), uuid.MustParse(id))
}

func TestUpdateMediaJob_VideoThumbnail_MadeLocally(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	c := testClient()
	acct := accountID("ab005")

	created, err := c.CreateVideoFromBytes(ctx, acct, minimalMP4(t, 1))
	if err != nil {
		t.Fatalf("create video: %v", err)
	}
	id := created.GetResult().GetId()
	beforeThumb := fetchURL(t, created.GetResult().GetImageThumbnail().GetUrl())
	testFfmpeg.Reset()

	updated, err := c.UpdateMediaFromBytes(ctx, acct, id, entity.VideoMetadataType, entity.MediaFieldThumbnail, minimalJPEG(4))
	if err != nil {
		t.Fatalf("update video thumbnail: %v", err)
	}
	for _, action := range []entity.FfmpegAction{entity.FfmpegActionConvertToMp4, entity.FfmpegActionExtractThumbnail, entity.FfmpegActionSliceVideo} {
		if n := testFfmpeg.Sent(action); n != 0 {
			t.Errorf("%s sent %d times, want none for an image thumbnail", action, n)
		}
	}
	if bytes.Equal(beforeThumb, fetchURL(t, updated.GetImageThumbnail().GetUrl())) {
		t.Error("expected thumbnail content to change after thumbnail update")
	}
	assertUpdateJobCleaned(t, uuid.MustParse(acct), uuid.MustParse(id))
}

func TestUpdateMediaJob_InvalidTarget_Fails(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	c := testClient()
	acct := accountID("ab006")

	created, err := c.CreateMemeFromBytes(ctx, acct, minimalJPEG(5))
	if err != nil {
		t.Fatalf("create meme: %v", err)
	}
	cases := []struct {
		name   string
		memeId string
		media  entity.MetadataType
		want   string
	}{
		{"missing meme", uuid.NewString(), entity.ImageMetadataType, "not found"},
		{"other media type", created.GetResult().GetId(), entity.VideoMetadataType, "is a image, not a video"},
	}
	for _, tc := range cases {
		_, err := c.UpdateMediaFromBytes(ctx, acct, tc.memeId, tc.media, entity.MediaFieldOriginal, minimalJPEG(6))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want a failed job: %q", tc.name, err, tc.want)
		}
	}
}

func TestSyncMediaRpcs_Rejected(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	c := testClient()
	acct := accountID("ab007")

	_, err := c.search.CreateMeme(ctx, &v1.CreateMemeRequest{AccountId: acct, Image: &v1.MediaDataDto{Data: minimalJPEG(1)}})
	if code := connect.CodeOf(err); code != connect.CodeUnimplemented {
		t.Errorf("CreateMeme: code = %v (%v), want unimplemented", code, err)
	}

	created, err := c.CreateMemeFromBytes(ctx, acct, minimalJPEG(1))
	if err != nil {
		t.Fatalf("create meme: %v", err)
	}
	_, err = c.UpdateMeme(ctx, &v1.UpdateMemeRequest{AccountIds: []string{acct}, Id: created.GetResult().GetId(), Thumbnail: &v1.MediaDataDto{Data: minimalJPEG(2)}})
	var cerr *connect.Error
	if !errors.As(err, &cerr) || cerr.Code() != connect.CodeInvalidArgument {
		t.Errorf("UpdateMeme with media: err = %v, want invalid argument", err)
	}
}

// TestCreateVideoJob_FrameEmbedder_EmbedsSliceFrames runs a video through an
// embedder without video input (OpenRouter): FRAMING asks ffmpeg for one
// frame per slice, and EMBEDDING embeds the frames as images.
func TestCreateVideoJob_FrameEmbedder_EmbedsSliceFrames(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	acct := accountID("ab008")
	testMockEmb.EmbedVideoAsFrames(true)

	// 20s at a 15s interval with 2s overlap: two slices.
	resp, err := testClient().CreateVideoFromBytes(ctx, acct, sizedMP4(t, 20, 4, 4))
	if err != nil {
		t.Fatalf("create video: %v", err)
	}
	id := createJobOf(t, resp.GetResult().GetId())
	j := waitCleaned(t, id)

	slices := len(j.Data.Slices)
	if slices < 2 {
		t.Fatalf("slices = %d, want at least 2", slices)
	}
	for i, sl := range j.Data.Slices {
		if sl.FramePath == "" {
			t.Errorf("slice %d has no frame", i)
		}
	}
	// One frame per slice, plus the thumbnail's.
	if n := testFfmpeg.Sent(entity.FfmpegActionExtractThumbnail); n != slices+1 {
		t.Errorf("extract_thumbnail sent %d times, want %d", n, slices+1)
	}
	got := requestStates(t, id)
	for i := range slices {
		kind := fmt.Sprintf("frame-%d", i)
		if len(got[kind]) != 1 || got[kind][0] != string(entity.JobRequestApplied) {
			t.Errorf("%s requests = %v, want one applied", kind, got[kind])
		}
	}
	if n := testMockEmb.ImageCallCount(); int(n) != slices {
		t.Errorf("image embeddings = %d, want one per slice frame (%d)", n, slices)
	}
	if len(j.Data.Embedding) != slices {
		t.Fatalf("embeddings = %d, want %d", len(j.Data.Embedding), slices)
	}
	for _, e := range j.Data.Embedding {
		if e.Type != entity.EmbeddingTypeVideo {
			t.Errorf("embedding type = %s, want video", e.Type)
		}
	}
}

// sizedMP4 makes a video of the given length and size, a keyframe per second
// so it can be sliced anywhere.
func sizedMP4(t *testing.T, seconds, width, height int) []byte {
	t.Helper()
	f, err := os.CreateTemp("", "test-video-*.mp4")
	if err != nil {
		t.Fatalf("sizedMP4: %v", err)
	}
	f.Close()
	t.Cleanup(func() { _ = os.Remove(f.Name()) })

	cmd := exec.Command("ffmpeg",
		"-f", "lavfi", "-i", fmt.Sprintf("color=c=0x336699:s=%dx%d:r=1:d=%d", width, height, seconds),
		"-c:v", "libx264", "-g", "1", "-t", fmt.Sprint(seconds), "-y", "-loglevel", "quiet", f.Name())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sizedMP4: ffmpeg: %v\n%s", err, out)
	}
	data, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatalf("sizedMP4: %v", err)
	}
	return data
}
