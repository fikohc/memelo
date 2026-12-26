package functional_test

import (
	"context"
	"slices"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/fikohc/memelo/gen/proto/v1"
	"github.com/fikohc/memelo/storage-service/entity"
)

func editTags(t *testing.T, acct, id string, tags ...string) (*v1.MemeDto, error) {
	t.Helper()
	resp, err := testClient().UpdateMeme(context.Background(), &v1.UpdateMemeRequest{
		AccountIds: []string{acct}, Id: id, Tags: &v1.TagNames{Names: tags},
	})
	return resp.GetResult(), err
}

// Hand-edited tags: only vocabulary tags can be added, a tag the meme has
// already is kept as it is, and the text's edit flag is left alone.
func TestUpdateMeme_EditTags(t *testing.T) {
	resetState(t)
	acct := accountID("ae001")
	id := createImage(t, acct, minimalJPEG(1))
	createTag(t, "cat", "", nil)
	createTag(t, "dog", "", nil)
	// "legacy" is on the meme but no longer in the vocabulary.
	patchMeme(t, acct, id, func(d *entity.ElasticImageMetaData) { d.Tags = []string{"legacy"} })

	meme, err := editTags(t, acct, id, " Cat ", "legacy", "cat")
	if err != nil {
		t.Fatalf("edit tags: %v", err)
	}
	if !slices.Equal(meme.GetTags(), []string{"cat", "legacy"}) || !meme.GetTagsEdited() || meme.GetEdited() {
		t.Errorf("tags = %v, tags_edited = %v, edited = %v; want [cat legacy], true, false",
			meme.GetTags(), meme.GetTagsEdited(), meme.GetEdited())
	}

	_, err = editTags(t, acct, id, "cat", "unicorn")
	if connectCode(err) != connect.CodeInvalidArgument {
		t.Errorf("adding an unknown tag: err = %v, want InvalidArgument", err)
	}
	if tags := memeTags(t, acct, id); !slices.Equal(tags, []string{"cat", "legacy"}) {
		t.Errorf("tags after a rejected edit = %v, want unchanged", tags)
	}

	meme, err = editTags(t, acct, id)
	if err != nil || len(meme.GetTags()) != 0 || !meme.GetTagsEdited() {
		t.Errorf("removing all tags: %v, %v", meme.GetTags(), err)
	}

	// A text update leaves the tags alone.
	editCaption(t, acct, id, "mine")
	if doc := memeDoc(t, acct, id); len(doc.Tags) != 0 || !doc.TagsEdited || !doc.Edited {
		t.Errorf("after a caption edit: tags %v, tagsEdited %v, edited %v", doc.Tags, doc.TagsEdited, doc.Edited)
	}
}

// Automatic tagging keeps hand-edited tags unless the recompute includes
// edited memes, which recomputes them and clears the flag.
func TestRecompute_HandEditedTagsKept(t *testing.T) {
	resetState(t)
	acct := accountID("ae002")
	id := createImage(t, acct, minimalJPEG(1))
	createTag(t, "cat", "", nil)
	createTag(t, "dog", "", nil)
	testTagger.SetScores(map[string]float64{"cat": 0.9})
	if _, err := editTags(t, acct, id, "dog"); err != nil {
		t.Fatalf("edit tags: %v", err)
	}

	// Only tags asked: nothing to do.
	wantState(t, recomputeMeme(t, acct, id, &v1.RecomputeOptions{ComputeTags: true}), v1.RecomputeJobStatus_STATE_SKIPPED)
	// With other work the job runs, but the tags stay.
	wantState(t, recomputeMeme(t, acct, id, &v1.RecomputeOptions{ComputeTags: true, ComputeExtractor: true}), v1.RecomputeJobStatus_STATE_DONE)
	if doc := memeDoc(t, acct, id); !slices.Equal(doc.Tags, []string{"dog"}) || !doc.TagsEdited {
		t.Errorf("tags = %v, tagsEdited = %v, want the hand-edited [dog]", doc.Tags, doc.TagsEdited)
	}

	// The compute-tags action leaves them alone too.
	st, _ := waitForAction(t, startAction(t, "compute-tags", ""))
	if st.Status != string(entity.JobStatusDone) {
		t.Fatalf("action status = %+v", st)
	}
	if tags := memeTags(t, acct, id); !slices.Equal(tags, []string{"dog"}) {
		t.Errorf("tags after compute-tags = %v, want [dog]", tags)
	}

	wantState(t, recomputeMeme(t, acct, id, &v1.RecomputeOptions{ComputeTags: true, IncludeManualEdited: true}), v1.RecomputeJobStatus_STATE_DONE)
	if doc := memeDoc(t, acct, id); !slices.Equal(doc.Tags, []string{"cat"}) || doc.TagsEdited {
		t.Errorf("tags = %v, tagsEdited = %v, want recomputed [cat] and the flag cleared", doc.Tags, doc.TagsEdited)
	}
}
