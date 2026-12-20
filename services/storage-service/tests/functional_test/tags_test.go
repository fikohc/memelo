package functional_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/fikohc/memelo/gen/proto/v1"
	"github.com/fikohc/memelo/storage-service/ocr"
)

func createTag(t *testing.T, name, description string, threshold *float64) *v1.TagDto {
	t.Helper()
	resp, err := testClient().Tags().CreateTag(context.Background(), &v1.CreateTagRequest{
		Name: name, Description: description, Threshold: threshold,
	})
	if err != nil {
		t.Fatalf("create tag %q: %v", name, err)
	}
	return resp.GetTag()
}

func createMemeWithScores(t *testing.T, acct string, seed int, scores map[string]float64) *v1.MemeDto {
	t.Helper()
	testTagger.SetScores(scores)
	resp, err := testClient().CreateMemeFromBytes(context.Background(), acct, minimalJPEG(seed))
	if err != nil {
		t.Fatalf("create meme %d: %v", seed, err)
	}
	return resp.GetResult()
}

func memeTags(t *testing.T, acct, id string) []string {
	t.Helper()
	meme, err := testClient().GetMeme(context.Background(), acct, id)
	if err != nil {
		t.Fatalf("get meme %s: %v", id, err)
	}
	return meme.GetTags()
}

func resultIds(resp *v1.SearchMemeResponse) []string {
	ids := []string{}
	for _, r := range resp.GetResults() {
		ids = append(ids, r.GetId())
	}
	return ids
}

func connectCode(err error) connect.Code {
	var ce *connect.Error
	if errors.As(err, &ce) {
		return ce.Code()
	}
	return connect.CodeUnknown
}

func TestTagCrud(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	tags := testClient().Tags()

	cat := createTag(t, "  Cat ", "a cat is shown", nil)
	if cat.GetName() != "cat" || cat.GetId() == "" || cat.Threshold != nil {
		t.Fatalf("created tag = %v, want normalized name", cat)
	}

	_, err := tags.CreateTag(ctx, &v1.CreateTagRequest{Name: "CAT"})
	if connectCode(err) != connect.CodeAlreadyExists {
		t.Errorf("duplicate name: error = %v, want AlreadyExists", err)
	}
	_, err = tags.CreateTag(ctx, &v1.CreateTagRequest{Name: "  "})
	if connectCode(err) != connect.CodeInvalidArgument {
		t.Errorf("empty name: error = %v, want InvalidArgument", err)
	}
	bad := 1.5
	_, err = tags.CreateTag(ctx, &v1.CreateTagRequest{Name: "dog", Threshold: &bad})
	if connectCode(err) != connect.CodeInvalidArgument {
		t.Errorf("threshold 1.5: error = %v, want InvalidArgument", err)
	}

	createTag(t, "dog", "", nil)
	list, err := tags.ListTags(ctx, &v1.ListTagsRequest{})
	if err != nil {
		t.Fatalf("list tags: %v", err)
	}
	if got := []string{list.GetTags()[0].GetName(), list.GetTags()[1].GetName()}; len(list.GetTags()) != 2 || !slices.Equal(got, []string{"cat", "dog"}) {
		t.Fatalf("list = %v, want cat, dog", list.GetTags())
	}

	strict := 0.85
	upd, err := tags.UpdateTag(ctx, &v1.UpdateTagRequest{Id: cat.GetId(), Name: "Kitty", Description: "a kitten", Threshold: &strict})
	if err != nil {
		t.Fatalf("update tag: %v", err)
	}
	if upd.GetTag().GetName() != "kitty" || upd.GetTag().GetDescription() != "a kitten" || upd.GetTag().GetThreshold() != strict {
		t.Errorf("updated tag = %v", upd.GetTag())
	}
	_, err = tags.UpdateTag(ctx, &v1.UpdateTagRequest{Id: cat.GetId(), Name: "dog"})
	if connectCode(err) != connect.CodeAlreadyExists {
		t.Errorf("rename to a taken name: error = %v, want AlreadyExists", err)
	}

	if _, err := tags.DeleteTag(ctx, &v1.DeleteTagRequest{Id: cat.GetId()}); err != nil {
		t.Fatalf("delete tag: %v", err)
	}
	_, err = tags.DeleteTag(ctx, &v1.DeleteTagRequest{Id: cat.GetId()})
	if connectCode(err) != connect.CodeNotFound {
		t.Errorf("delete again: error = %v, want NotFound", err)
	}
}

func TestTagging_CreateMemeKeepsTagsAboveThreshold(t *testing.T) {
	resetState(t)
	acct := accountID("fa001")
	strict := 0.9
	createTag(t, "cat", "a cat is shown", nil)
	createTag(t, "dog", "", nil)
	createTag(t, "wojak", "drawn bald sad man", &strict)
	testMockEx.SetResult(&ocr.MediaExtractResult{Caption: "sad cat", OnScreenText: "monday"})

	// Global threshold 0.6 (default); wojak needs 0.9.
	meme := createMemeWithScores(t, acct, 1, map[string]float64{"cat": 0.8, "dog": 0.3, "wojak": 0.85})

	if got := meme.GetTags(); !slices.Equal(got, []string{"cat"}) {
		t.Errorf("tags = %v, want [cat]", got)
	}
	candidates, hint := testTagger.LastCall()
	if len(candidates) != 3 || candidates[2].Description != "drawn bald sad man" {
		t.Errorf("candidates = %v, want the 3 tags of the vocabulary", candidates)
	}
	if hint != "Caption: sad cat\nText on the image: monday" {
		t.Errorf("hint = %q, want the extraction's caption and text", hint)
	}
}

func TestTagging_NoVocabularyNoCall(t *testing.T) {
	resetState(t)
	meme := createMemeWithScores(t, accountID("fa002"), 1, map[string]float64{"cat": 0.99})

	if n := testTagger.CallCount(); n != 0 {
		t.Errorf("tagger called %d times without tags", n)
	}
	if len(meme.GetTags()) != 0 {
		t.Errorf("tags = %v, want none", meme.GetTags())
	}
}

func TestTagging_NoTagsErrorSavesMemeWithoutTags(t *testing.T) {
	resetState(t)
	createTag(t, "cat", "", nil)
	testTagger.SetError(fmt.Errorf("blocked: %w", ocr.ErrNoTags))

	meme := createMemeWithScores(t, accountID("fa003"), 1, nil)
	if meme.GetId() == "" || len(meme.GetTags()) != 0 {
		t.Errorf("meme = %v, want it saved without tags", meme)
	}
}

func TestTagging_RetryableErrorFailsAfterAttempts(t *testing.T) {
	resetState(t)
	createTag(t, "cat", "", nil)
	testTagger.SetError(errors.New("rate limited"))

	_, err := testClient().CreateMemeFromBytes(context.Background(), accountID("fa004"), minimalJPEG(1))
	if err == nil {
		t.Fatal("create meme succeeded, want the job to fail")
	}
	// MaxAttempts in the test config is 2.
	if n := testTagger.CallCount(); n != 2 {
		t.Errorf("tagger called %d times, want 2 attempts", n)
	}
}

func TestTagging_VideoIsNotTagged(t *testing.T) {
	resetState(t)
	createTag(t, "cat", "", nil)
	testTagger.SetScores(map[string]float64{"cat": 0.99})

	resp, err := testClient().CreateVideoFromBytes(context.Background(), accountID("fa005"), minimalMP4(t, 1))
	if err != nil {
		t.Fatalf("create video: %v", err)
	}
	if n := testTagger.CallCount(); n != 0 {
		t.Errorf("tagger called %d times for a video", n)
	}
	if len(resp.GetResult().GetTags()) != 0 {
		t.Errorf("video tags = %v, want none", resp.GetResult().GetTags())
	}
}

func TestSearch_QueryMatchingATagRanksTaggedMemeFirst(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	acct := accountID("fa006")
	createTag(t, "cat", "", nil)
	tagged := createMemeWithScores(t, acct, 1, map[string]float64{"cat": 0.9})
	untagged := createMemeWithScores(t, acct, 2, nil)

	resp, err := testClient().SearchMeme(ctx, acct, "cat", 10)
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	ids := resultIds(resp)
	if len(ids) == 0 || ids[0] != tagged.GetId() {
		t.Fatalf("results = %v, want the tagged meme %s first (untagged %s)", ids, tagged.GetId(), untagged.GetId())
	}
}

func TestSearch_TagFilter(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	c := testClient()
	acct := accountID("fa007")
	createTag(t, "cat", "", nil)
	createTag(t, "dog", "", nil)
	both := createMemeWithScores(t, acct, 1, map[string]float64{"cat": 0.9, "dog": 0.9})
	catOnly := createMemeWithScores(t, acct, 2, map[string]float64{"cat": 0.9})
	createMemeWithScores(t, acct, 3, nil)

	cases := []struct {
		name  string
		query string
		tags  []string
		want  []string
	}{
		{"all searcher, one tag", "", []string{"cat"}, []string{both.GetId(), catOnly.GetId()}},
		{"all searcher, every tag must match", "", []string{"cat", "dog"}, []string{both.GetId()}},
		{"tag names are normalized", "", []string{" CAT "}, []string{both.GetId(), catOnly.GetId()}},
		{"unknown tag", "", []string{"giraffe"}, []string{}},
		{"hybrid searcher (text and kNN) is filtered", "something", []string{"dog"}, []string{both.GetId()}},
	}
	for _, tc := range cases {
		resp, err := c.SearchMemeWithTags(ctx, acct, tc.query, 10, tc.tags)
		if err != nil {
			t.Fatalf("%s: search: %v", tc.name, err)
		}
		got := resultIds(resp)
		slices.Sort(got)
		want := slices.Clone(tc.want)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s: results = %v, want %v", tc.name, got, want)
		}
	}
}

func TestRecompute_ComputeTags(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	c := testClient()
	acct := accountID("fa008")
	meme := createMemeWithScores(t, acct, 1, nil)
	if len(meme.GetTags()) != 0 {
		t.Fatalf("tags before = %v, want none", meme.GetTags())
	}

	recompute := func(computeTags bool) {
		t.Helper()
		job, err := c.StartRecompute(ctx, &v1.RecomputeRequest{Options: &v1.RecomputeOptions{ComputeTags: computeTags}})
		if err != nil {
			t.Fatalf("start recompute: %v", err)
		}
		if st := waitForRecompute(t, ctx, c, job.GetJobId(), 30*time.Second); st.GetState() != v1.RecomputeJobStatus_STATE_DONE || len(st.GetErrors()) != 0 {
			t.Fatalf("recompute = %v", st)
		}
	}

	createTag(t, "cat", "", nil)
	testTagger.SetScores(map[string]float64{"cat": 0.9})
	recompute(true)
	if got := memeTags(t, acct, meme.GetId()); !slices.Equal(got, []string{"cat"}) {
		t.Fatalf("tags after ComputeTags = %v, want [cat]", got)
	}

	// Without ComputeTags the tags are kept, and the tagger isn't asked.
	testTagger.Reset()
	testTagger.SetScores(map[string]float64{})
	recompute(false)
	if got := memeTags(t, acct, meme.GetId()); !slices.Equal(got, []string{"cat"}) {
		t.Errorf("tags after recompute without ComputeTags = %v, want [cat]", got)
	}
	if n := testTagger.CallCount(); n != 0 {
		t.Errorf("tagger called %d times without ComputeTags", n)
	}

	// Re-tagging with no tag above the threshold clears them.
	recompute(true)
	if got := memeTags(t, acct, meme.GetId()); len(got) != 0 {
		t.Errorf("tags after re-tagging = %v, want none", got)
	}
}

func TestTagRenameAndDeleteRewriteMemes(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	acct := accountID("fa009")
	cat := createTag(t, "cat", "", nil)
	createTag(t, "dog", "", nil)
	meme := createMemeWithScores(t, acct, 1, map[string]float64{"cat": 0.9, "dog": 0.8})

	if _, err := testClient().Tags().UpdateTag(ctx, &v1.UpdateTagRequest{Id: cat.GetId(), Name: "kitty"}); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if got := memeTags(t, acct, meme.GetId()); !slices.Equal(got, []string{"kitty", "dog"}) {
		t.Errorf("tags after rename = %v, want [kitty dog]", got)
	}
	resp, err := testClient().SearchMemeWithTags(ctx, acct, "", 10, []string{"kitty"})
	if err != nil || len(resp.GetResults()) != 1 {
		t.Errorf("filter by renamed tag = %v, %v; want the meme", resultIds(resp), err)
	}

	if _, err := testClient().Tags().DeleteTag(ctx, &v1.DeleteTagRequest{Id: cat.GetId()}); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if got := memeTags(t, acct, meme.GetId()); !slices.Equal(got, []string{"dog"}) {
		t.Errorf("tags after delete = %v, want [dog]", got)
	}
}
