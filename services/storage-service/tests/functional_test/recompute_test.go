package functional_test //nolint

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"os/exec"
	"slices"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/fikohc/memelo/gen/proto/v1"
	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/storage"
	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"
)

func waitForRecompute(t *testing.T, ctx context.Context, c *TestClient, jobID string, timeout time.Duration) *v1.RecomputeJobStatus {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		status, err := c.GetRecomputeStatus(ctx, jobID)
		if err != nil {
			t.Fatalf("get recompute status: %v", err)
		}
		switch status.GetState() {
		case v1.RecomputeJobStatus_STATE_DONE, v1.RecomputeJobStatus_STATE_FAILED,
			v1.RecomputeJobStatus_STATE_DUPLICATE, v1.RecomputeJobStatus_STATE_SKIPPED:
			return status
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("recompute job %s did not finish within %s", jobID, timeout)
	return nil
}

func startRecompute(t *testing.T, acct, memeId string, opts *v1.RecomputeOptions) string {
	t.Helper()
	job, err := testClient().StartRecompute(context.Background(), &v1.RecomputeRequest{AccountIds: []string{acct}, MemeId: memeId, Options: opts})
	if err != nil {
		t.Fatalf("start recompute of %s: %v", memeId, err)
	}
	if job.GetJobId() == "" {
		t.Fatal("expected a job id")
	}
	return job.GetJobId()
}

// recomputeMeme recomputes one meme and waits for its job to finish.
func recomputeMeme(t *testing.T, acct, memeId string, opts *v1.RecomputeOptions) *v1.RecomputeJobStatus {
	t.Helper()
	return waitForRecompute(t, context.Background(), testClient(), startRecompute(t, acct, memeId, opts), 30*time.Second)
}

func memeDoc(t *testing.T, acct, id string) *entity.ElasticImageMetaData {
	t.Helper()
	doc, err := testMetadata.GetById(context.Background(), []uuid.UUID{uuid.MustParse(acct)}, uuid.MustParse(id))
	if err != nil {
		t.Fatalf("get meme %s: %v", id, err)
	}
	return doc
}

// patchMeme changes a stored meme document directly, e.g. to make two memes
// duplicates of each other.
func patchMeme(t *testing.T, acct, id string, change func(*entity.ElasticImageMetaData)) {
	t.Helper()
	doc := memeDoc(t, acct, id)
	if doc == nil {
		t.Fatalf("meme %s not found", id)
	}
	change(doc)
	if err := testMetadata.Save(context.Background(), doc); err != nil {
		t.Fatalf("save meme %s: %v", id, err)
	}
}

func editCaption(t *testing.T, acct, id, caption string) {
	t.Helper()
	if _, err := testClient().UpdateMeme(context.Background(), &v1.UpdateMemeRequest{AccountIds: []string{acct}, Id: id, Caption: &caption}); err != nil {
		t.Fatalf("edit meme %s: %v", id, err)
	}
}

// jpegOfSize is a distinct JPEG of the given size.
func jpegOfSize(seed, w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{R: uint8(seed*25 + x), G: uint8(seed*37 + y), B: uint8(seed * 59), A: 255})
		}
	}
	var buf bytes.Buffer
	_ = jpeg.Encode(&buf, img, nil)
	return buf.Bytes()
}

// mp4OfSize is a distinct one-second MP4 of the given size.
func mp4OfSize(t *testing.T, seed, w, h int) []byte {
	t.Helper()
	f, err := os.CreateTemp("", "test-video-*.mp4")
	if err != nil {
		t.Fatalf("mp4OfSize: %v", err)
	}
	f.Close()
	t.Cleanup(func() { _ = os.Remove(f.Name()) })
	colorStr := fmt.Sprintf("0x%02X%02X%02X", uint8(seed*25), uint8(seed*37), uint8(seed*59))
	cmd := exec.Command("ffmpeg", "-f", "lavfi", "-i", fmt.Sprintf("color=c=%s:s=%dx%d:r=1:d=1", colorStr, w, h),
		"-c:v", "libx264", "-t", "1", "-y", "-loglevel", "quiet", f.Name())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("mp4OfSize: ffmpeg: %v\n%s", err, out)
	}
	data, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatalf("mp4OfSize: %v", err)
	}
	return data
}

func createImage(t *testing.T, acct string, data []byte) string {
	t.Helper()
	resp, err := testClient().CreateMemeFromBytes(context.Background(), acct, data)
	if err != nil || resp.GetStatus() != v1.CreateMemeStatus_STATUS_NEW {
		t.Fatalf("create image: %v, %v", resp.GetStatus(), err)
	}
	return resp.GetResult().GetId()
}

func createVideo(t *testing.T, acct string, data []byte) string {
	t.Helper()
	resp, err := testClient().CreateVideoFromBytes(context.Background(), acct, data)
	if err != nil || resp.GetStatus() != v1.CreateMemeStatus_STATUS_NEW {
		t.Fatalf("create video: %v, %v", resp.GetStatus(), err)
	}
	return resp.GetResult().GetId()
}

func wantState(t *testing.T, st *v1.RecomputeJobStatus, want v1.RecomputeJobStatus_State) {
	t.Helper()
	if st.GetState() != want {
		t.Fatalf("recompute state = %s (error %q), want %s", st.GetState(), st.GetError(), want)
	}
}

func TestRecompute_ExtractorAndEmbedding(t *testing.T) {
	resetState(t)
	acct := accountID("ec001")
	id := createImage(t, acct, minimalJPEG(1))
	testMockEx.Reset()
	testMockEmb.Reset()

	st := recomputeMeme(t, acct, id, &v1.RecomputeOptions{ComputeExtractor: true, ComputeEmbedding: true})
	wantState(t, st, v1.RecomputeJobStatus_STATE_DONE)
	if st.GetMemeId() != id {
		t.Errorf("meme id = %s, want %s", st.GetMemeId(), id)
	}
	if n := testMockEx.CallCount(); n != 1 {
		t.Errorf("extractor calls = %d, want 1", n)
	}
	if n := testMockEmb.CallCount(); n != 1 {
		t.Errorf("embedder calls = %d, want 1", n)
	}
}

func TestRecompute_OnlyAskedSteps(t *testing.T) {
	resetState(t)
	acct := accountID("ec002")
	id := createImage(t, acct, minimalJPEG(1))

	testMockEx.Reset()
	testMockEmb.Reset()
	wantState(t, recomputeMeme(t, acct, id, &v1.RecomputeOptions{ComputeEmbedding: true}), v1.RecomputeJobStatus_STATE_DONE)
	if n := testMockEx.CallCount(); n != 0 {
		t.Errorf("extractor calls without ComputeExtractor = %d, want 0", n)
	}
	if n := testMockEmb.CallCount(); n == 0 {
		t.Error("embedder not called with ComputeEmbedding")
	}

	testMockEx.Reset()
	testMockEmb.Reset()
	wantState(t, recomputeMeme(t, acct, id, &v1.RecomputeOptions{ComputeExtractor: true}), v1.RecomputeJobStatus_STATE_DONE)
	if n := testMockEmb.CallCount(); n != 0 {
		t.Errorf("embedder calls without ComputeEmbedding = %d, want 0", n)
	}
	if n := testMockEx.CallCount(); n == 0 {
		t.Error("extractor not called with ComputeExtractor")
	}
}

func TestRecompute_InvalidRequests(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	c := testClient()
	acct := accountID("ec003")
	id := createImage(t, acct, minimalJPEG(1))

	cases := map[string]struct {
		req  *v1.RecomputeRequest
		code connect.Code
	}{
		"no options":    {&v1.RecomputeRequest{AccountIds: []string{acct}, MemeId: id}, connect.CodeInvalidArgument},
		"no option set": {&v1.RecomputeRequest{AccountIds: []string{acct}, MemeId: id, Options: &v1.RecomputeOptions{IncludeManualEdited: true}}, connect.CodeInvalidArgument},
		"bad meme id":   {&v1.RecomputeRequest{AccountIds: []string{acct}, MemeId: "nope", Options: &v1.RecomputeOptions{ComputeTags: true}}, connect.CodeInvalidArgument},
		"bad account":   {&v1.RecomputeRequest{AccountIds: []string{"nope"}, MemeId: id, Options: &v1.RecomputeOptions{ComputeTags: true}}, connect.CodeInvalidArgument},
		"unknown meme":  {&v1.RecomputeRequest{AccountIds: []string{acct}, MemeId: uuid.NewString(), Options: &v1.RecomputeOptions{ComputeTags: true}}, connect.CodeNotFound},
		"other account": {&v1.RecomputeRequest{AccountIds: []string{accountID("ec0ff")}, MemeId: id, Options: &v1.RecomputeOptions{ComputeTags: true}}, connect.CodeNotFound},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := c.StartRecompute(ctx, tc.req); connect.CodeOf(err) != tc.code {
				t.Fatalf("err = %v, want %s", err, tc.code)
			}
		})
	}
	if _, err := c.GetRecomputeStatus(ctx, uuid.NewString()); connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("status of an unknown job: err = %v, want NotFound", err)
	}
}

// A recompute keeps the stored hash and original: nothing is re-encoded.
func TestRecompute_KeepsHashAndOriginal(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	acct := accountID("ec004")
	id := createImage(t, acct, minimalJPEG(4))
	before := memeDoc(t, acct, id)
	path := storage.MediaObjectPath(before.S3Id, storage.ImageJpegOriginal)
	stat, err := testMinioClient.StatObject(ctx, testMediaBucket, path, minio.StatObjectOptions{})
	if err != nil {
		t.Fatalf("stat original: %v", err)
	}

	st := recomputeMeme(t, acct, id, &v1.RecomputeOptions{ComputeExtractor: true, ComputeEmbedding: true, UpdateStorageItems: true})
	wantState(t, st, v1.RecomputeJobStatus_STATE_DONE)

	after := memeDoc(t, acct, id)
	if after.Hash != before.Hash {
		t.Errorf("hash = %q, want the stored %q", after.Hash, before.Hash)
	}
	statAfter, err := testMinioClient.StatObject(ctx, testMediaBucket, path, minio.StatObjectOptions{})
	if err != nil {
		t.Fatalf("stat original after: %v", err)
	}
	if statAfter.ETag != stat.ETag || !statAfter.LastModified.Equal(stat.LastModified) {
		t.Errorf("original rewritten: etag %s -> %s", stat.ETag, statAfter.ETag)
	}
}

func TestRecompute_Video_NotReencoded(t *testing.T) {
	resetState(t)
	acct := accountID("ec005")
	id := createVideo(t, acct, minimalMP4(t, 1))
	testFfmpeg.Reset()

	wantState(t, recomputeMeme(t, acct, id, &v1.RecomputeOptions{ComputeEmbedding: true}), v1.RecomputeJobStatus_STATE_DONE)
	if n := testFfmpeg.Sent(entity.FfmpegActionConvertToMp4); n != 0 {
		t.Errorf("convert requests = %d, want none", n)
	}
	if n := testFfmpeg.Sent(entity.FfmpegActionSliceVideo); n != 1 {
		t.Errorf("slice requests = %d, want 1 (embeddings are per slice)", n)
	}
}

// Same hash: the older meme is deleted, whichever of the two is recomputed.
func TestRecompute_HashDuplicate_DeletesOlder(t *testing.T) {
	for _, recomputeOlder := range []bool{true, false} {
		t.Run(fmt.Sprintf("recompute older=%v", recomputeOlder), func(t *testing.T) {
			resetState(t)
			acct := accountID("ec006")
			older := createImage(t, acct, minimalJPEG(1))
			newer := createImage(t, acct, minimalJPEG(2))
			hash := memeDoc(t, acct, older).Hash
			patchMeme(t, acct, newer, func(d *entity.ElasticImageMetaData) { d.Hash = hash })

			target := newer
			if recomputeOlder {
				target = older
			}
			st := recomputeMeme(t, acct, target, &v1.RecomputeOptions{CheckDuplicates: true})
			if recomputeOlder {
				wantState(t, st, v1.RecomputeJobStatus_STATE_DUPLICATE)
				if st.GetMemeId() != newer {
					t.Errorf("kept = %s, want the newer %s", st.GetMemeId(), newer)
				}
			} else {
				wantState(t, st, v1.RecomputeJobStatus_STATE_DONE)
				if st.GetDeletedMemeId() != older {
					t.Errorf("deleted = %s, want the older %s", st.GetDeletedMemeId(), older)
				}
			}
			if memeDoc(t, acct, older) != nil {
				t.Error("the older meme is still there")
			}
			if memeDoc(t, acct, newer) == nil {
				t.Error("the newer meme was deleted")
			}
			if left := objectsUnder(t, testMediaBucket, ""); len(left) != 2 {
				t.Errorf("media objects = %v, want the newer meme's two", left)
			}
		})
	}
}

// Same embedding: the meme of lower resolution goes; for equal ones the older.
func TestRecompute_EmbeddingDuplicate_ResolutionThenAge(t *testing.T) {
	cases := []struct {
		name               string
		firstSize, secSize int
		recomputeFirst     bool
		wantDeleted        int // 0: first, 1: second
	}{
		{"larger kept, recompute larger", 40, 20, true, 1},
		{"larger kept, recompute smaller", 40, 20, false, 1},
		{"smaller first, recompute it", 20, 40, true, 0},
		{"equal: older goes", 20, 20, false, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resetState(t)
			acct := accountID("ec007")
			ids := []string{
				createImage(t, acct, jpegOfSize(1, tc.firstSize, tc.firstSize)),
				createImage(t, acct, jpegOfSize(2, tc.secSize, tc.secSize)),
			}
			emb := memeDoc(t, acct, ids[0]).EmbeddingList
			patchMeme(t, acct, ids[1], func(d *entity.ElasticImageMetaData) { d.EmbeddingList = emb })
			testMockEx.SetCheckDuplicateResult(true)

			target := 1
			if tc.recomputeFirst {
				target = 0
			}
			st := recomputeMeme(t, acct, ids[target], &v1.RecomputeOptions{CheckDuplicates: true})
			deleted, kept := ids[tc.wantDeleted], ids[1-tc.wantDeleted]
			if tc.wantDeleted == target {
				wantState(t, st, v1.RecomputeJobStatus_STATE_DUPLICATE)
				if st.GetMemeId() != kept {
					t.Errorf("kept = %s, want %s", st.GetMemeId(), kept)
				}
			} else {
				wantState(t, st, v1.RecomputeJobStatus_STATE_DONE)
				if st.GetDeletedMemeId() != deleted {
					t.Errorf("deleted = %s, want %s", st.GetDeletedMemeId(), deleted)
				}
			}
			if memeDoc(t, acct, deleted) != nil || memeDoc(t, acct, kept) == nil {
				t.Errorf("want %s deleted and %s kept", deleted, kept)
			}
		})
	}
}

func TestRecompute_VideoDuplicate_ProbedLargerKept(t *testing.T) {
	resetState(t)
	acct := accountID("ec008")
	larger := createVideo(t, acct, mp4OfSize(t, 1, 16, 16))
	smaller := createVideo(t, acct, mp4OfSize(t, 2, 8, 8))
	emb := memeDoc(t, acct, larger).EmbeddingList
	patchMeme(t, acct, smaller, func(d *entity.ElasticImageMetaData) { d.EmbeddingList = emb })
	testFfmpeg.Reset()

	// The larger one is recomputed, and the smaller one goes.
	st := recomputeMeme(t, acct, larger, &v1.RecomputeOptions{CheckDuplicates: true})
	wantState(t, st, v1.RecomputeJobStatus_STATE_DONE)
	if st.GetDeletedMemeId() != smaller {
		t.Errorf("deleted = %s, want the smaller %s", st.GetDeletedMemeId(), smaller)
	}
	if n := testFfmpeg.Sent(entity.FfmpegActionProbe); n != 2 {
		t.Errorf("probe requests = %d, want 2", n)
	}
	if memeDoc(t, acct, smaller) != nil || memeDoc(t, acct, larger) == nil {
		t.Error("want the smaller video deleted and the larger kept")
	}
}

// A manually edited meme is never deleted as a duplicate without
// include_manual_edited: both stay.
func TestRecompute_EditedDuplicate_Kept(t *testing.T) {
	resetState(t)
	acct := accountID("ec009")
	older := createImage(t, acct, minimalJPEG(1))
	newer := createImage(t, acct, minimalJPEG(2))
	patchMeme(t, acct, newer, func(d *entity.ElasticImageMetaData) { d.Hash = memeDoc(t, acct, older).Hash })
	editCaption(t, acct, older, "mine")

	st := recomputeMeme(t, acct, newer, &v1.RecomputeOptions{CheckDuplicates: true})
	wantState(t, st, v1.RecomputeJobStatus_STATE_DONE)
	if st.DeletedMemeId != nil {
		t.Errorf("deleted = %s, want nothing", st.GetDeletedMemeId())
	}
	if memeDoc(t, acct, older) == nil || memeDoc(t, acct, newer) == nil {
		t.Fatal("want both memes kept")
	}

	// With include_manual_edited the older, edited meme goes.
	st = recomputeMeme(t, acct, newer, &v1.RecomputeOptions{CheckDuplicates: true, IncludeManualEdited: true})
	wantState(t, st, v1.RecomputeJobStatus_STATE_DONE)
	if st.GetDeletedMemeId() != older || memeDoc(t, acct, older) != nil {
		t.Errorf("deleted = %s, want the older %s", st.GetDeletedMemeId(), older)
	}
}

// Recomputing both memes of a pair at once deletes one of them only.
func TestRecompute_PairAtOnce_DeletesOne(t *testing.T) {
	resetState(t)
	acct := accountID("ec00a")
	older := createImage(t, acct, minimalJPEG(1))
	newer := createImage(t, acct, minimalJPEG(2))
	patchMeme(t, acct, newer, func(d *entity.ElasticImageMetaData) { d.Hash = memeDoc(t, acct, older).Hash })

	jobs := []string{
		startRecompute(t, acct, older, &v1.RecomputeOptions{CheckDuplicates: true}),
		startRecompute(t, acct, newer, &v1.RecomputeOptions{CheckDuplicates: true}),
	}
	var wg sync.WaitGroup
	states := make([]*v1.RecomputeJobStatus, len(jobs))
	for i, id := range jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			states[i] = waitForRecompute(t, context.Background(), testClient(), id, 30*time.Second)
		}()
	}
	wg.Wait()
	for _, st := range states {
		if st.GetState() == v1.RecomputeJobStatus_STATE_FAILED {
			t.Errorf("recompute failed: %s", st.GetError())
		}
	}
	if memeDoc(t, acct, older) != nil {
		t.Error("the older meme is still there")
	}
	if memeDoc(t, acct, newer) == nil {
		t.Fatal("both memes were deleted")
	}
}

// The edit flag guards the editable fields only: tags are still computed,
// and the flag stays.
func TestRecompute_EditedMeme_GetsTagsKeepsEdits(t *testing.T) {
	resetState(t)
	acct := accountID("ec00b")
	id := createImage(t, acct, minimalJPEG(1))
	createTag(t, "cat", "", nil)
	testTagger.SetScores(map[string]float64{"cat": 0.9})
	editCaption(t, acct, id, "mine")
	testMockEx.Reset()

	st := recomputeMeme(t, acct, id, &v1.RecomputeOptions{ComputeExtractor: true, UpdateStorageItems: true, ComputeTags: true})
	wantState(t, st, v1.RecomputeJobStatus_STATE_DONE)
	meme, err := testClient().GetMeme(context.Background(), acct, id)
	if err != nil {
		t.Fatalf("get meme: %v", err)
	}
	if !slices.Equal(meme.GetTags(), []string{"cat"}) {
		t.Errorf("tags = %v, want [cat]", meme.GetTags())
	}
	if meme.GetCaption() != "mine" || !meme.GetEdited() {
		t.Errorf("caption = %q, edited = %v, want the edit kept", meme.GetCaption(), meme.GetEdited())
	}
	if n := testMockEx.CallCount(); n != 0 {
		t.Errorf("extractor calls for an edited meme = %d, want 0", n)
	}

	// Only editable fields asked: nothing to do.
	wantState(t, recomputeMeme(t, acct, id, &v1.RecomputeOptions{ComputeExtractor: true}), v1.RecomputeJobStatus_STATE_SKIPPED)

	// include_manual_edited recomputes the text and clears the flag.
	wantState(t, recomputeMeme(t, acct, id, &v1.RecomputeOptions{ComputeExtractor: true, IncludeManualEdited: true}), v1.RecomputeJobStatus_STATE_DONE)
	if doc := memeDoc(t, acct, id); doc.Edited {
		t.Error("edited after recomputing the edited fields, want cleared")
	}
}

// A duplicate check of a meme without a stored embedding computes one.
func TestRecompute_CheckDuplicates_WithoutEmbedding(t *testing.T) {
	resetState(t)
	acct := accountID("ec00c")
	id := createImage(t, acct, minimalJPEG(1))
	patchMeme(t, acct, id, func(d *entity.ElasticImageMetaData) { d.EmbeddingList = nil })
	testMockEmb.Reset()

	wantState(t, recomputeMeme(t, acct, id, &v1.RecomputeOptions{CheckDuplicates: true}), v1.RecomputeJobStatus_STATE_DONE)
	if n := testMockEmb.CallCount(); n == 0 {
		t.Error("embedder not called")
	}
	if doc := memeDoc(t, acct, id); len(doc.EmbeddingList) == 0 {
		t.Error("embedding not saved")
	}
}

// A document changed since it was read is not overwritten.
func TestSaveIfUnchanged_ChangedDocument_Rejected(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	acct := accountID("ec00d")
	id := createImage(t, acct, minimalJPEG(1))
	stale := memeDoc(t, acct, id)
	editCaption(t, acct, id, "mine")

	stale.Tags = []string{"x"}
	if err := testMetadata.SaveIfUnchanged(ctx, stale); !errors.Is(err, storage.ErrDocumentChanged) {
		t.Fatalf("save of a stale document: err = %v, want ErrDocumentChanged", err)
	}
	fresh := memeDoc(t, acct, id)
	if fresh.ResultData == nil || fresh.ResultData.Caption != "mine" {
		t.Fatalf("the edit was overwritten: %+v", fresh.ResultData)
	}
	fresh.Tags = []string{"x"}
	if err := testMetadata.SaveIfUnchanged(ctx, fresh); err != nil {
		t.Fatalf("save of a fresh document: %v", err)
	}
}
