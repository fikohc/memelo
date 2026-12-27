package functional_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/storage"
	"github.com/google/uuid"
)

// Tests of the MetadataStorageService contract, run against the backend under
// test (TEST_METADATA_BACKEND).

// unitVector is a vector of the test dimension with 1 at i.
func unitVector(i int) []float32 {
	v := make([]float32, mockEmbeddingDimensions)
	v[i%mockEmbeddingDimensions] = 1
	return v
}

func embeddingOf(v []float32) entity.EmbeddingItem {
	return entity.EmbeddingItem{Data: v, Model: "test", Type: "image"}
}

type memeOpt func(m *entity.MemeMetadata)

func withText(s string) memeOpt { return func(m *entity.MemeMetadata) { m.Result = s } }
func withTags(tags ...string) memeOpt {
	return func(m *entity.MemeMetadata) { m.Tags = tags }
}
func withType(t entity.MetadataType) memeOpt {
	return func(m *entity.MemeMetadata) { m.Type = t }
}
func withCreated(c int64) memeOpt { return func(m *entity.MemeMetadata) { m.Created = c } }
func withHash(h string) memeOpt   { return func(m *entity.MemeMetadata) { m.Hash = h } }
func withEmbeddings(vs ...[]float32) memeOpt {
	return func(m *entity.MemeMetadata) {
		m.EmbeddingList = nil
		for _, v := range vs {
			m.EmbeddingList = append(m.EmbeddingList, embeddingOf(v))
		}
	}
}

// saveMeme saves a meme of the account straight into the metadata storage.
func saveMeme(t *testing.T, acct string, i int, opts ...memeOpt) *entity.MemeMetadata {
	t.Helper()
	m := &entity.MemeMetadata{
		ImageId:       uuid.New(),
		S3Id:          uuid.New(),
		AccountId:     uuid.MustParse(acct),
		Type:          entity.ImageMetadataType,
		ThumbSize:     &entity.Sizes{Width: 10, Height: 10},
		Created:       int64(1000 + i),
		EmbeddingList: []entity.EmbeddingItem{embeddingOf(unitVector(i))},
	}
	for _, o := range opts {
		o(m)
	}
	if err := testMetadata.Save(context.Background(), m); err != nil {
		t.Fatalf("save meme %d: %v", i, err)
	}
	return m
}

func ids(ms []*entity.MemeMetadata) []uuid.UUID {
	out := make([]uuid.UUID, len(ms))
	for i, m := range ms {
		out[i] = m.ImageId
	}
	return out
}

func hybrid(t *testing.T, acct, query string, q []float32, filter entity.SearchFilter, after entity.Cursor, size int) ([]*entity.MemeMetadata, entity.Cursor) {
	t.Helper()
	res, next, err := testMetadata.SearchHybridOrderByScore(context.Background(), []uuid.UUID{uuid.MustParse(acct)},
		query, embeddingOf(q), filter, after, size)
	if err != nil {
		t.Fatalf("hybrid search %q: %v", query, err)
	}
	return res, next
}

// Paging through a hybrid search returns every hit once, and only the
// account's memes.
func TestMetadata_HybridSearch_PagesReturnEachHitOnce(t *testing.T) {
	resetState(t)
	acct, other := accountID("ad001"), accountID("ad002")
	var want []uuid.UUID
	for i := range 23 {
		text := "a dog"
		if i%2 == 0 {
			text = "a cat sitting"
		}
		want = append(want, saveMeme(t, acct, i, withText(text)).ImageId)
	}
	saveMeme(t, other, 99, withText("a cat sitting"))

	var got []uuid.UUID
	var key entity.Cursor
	for page := 0; page < 10; page++ {
		res, next := hybrid(t, acct, "cat", unitVector(1), entity.SearchFilter{}, key, 5)
		got = append(got, ids(res)...)
		if len(res) < 5 {
			break
		}
		key = next
	}
	slices.SortFunc(want, func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) })
	sorted := slices.Clone(got)
	slices.SortFunc(sorted, func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) })
	if !slices.Equal(sorted, want) {
		t.Fatalf("pages returned %d ids (%d distinct expected), got %v", len(got), len(want), got)
	}
}

// A text match with a typo ranks first, before memes only near the vector.
func TestMetadata_HybridSearch_FuzzyTextMatchFirst(t *testing.T) {
	resetState(t)
	acct := accountID("ad003")
	for i := range 5 {
		saveMeme(t, acct, i+10, withText("nothing to see"))
	}
	match := saveMeme(t, acct, 500, withText("a kitten sleeping on a keyboard"))

	res, _ := hybrid(t, acct, "sleping", unitVector(10), entity.SearchFilter{}, "", 10)
	if len(res) == 0 || res[0].ImageId != match.ImageId {
		t.Fatalf("first hit = %v, want the text match %s", ids(res), match.ImageId)
	}
}

// Tag and type filters apply to text and vector hits alike, and to listings.
func TestMetadata_Filters_TagsAndType(t *testing.T) {
	resetState(t)
	acct := accountID("ad004")
	both := saveMeme(t, acct, 1, withText("cat"), withTags("cat", "funny"))
	saveMeme(t, acct, 2, withText("cat"), withTags("cat"))
	video := saveMeme(t, acct, 3, withText("cat"), withTags("cat", "funny"), withType(entity.VideoMetadataType))
	saveMeme(t, acct, 4, withText("dog"))

	res, _ := hybrid(t, acct, "cat", unitVector(1), entity.SearchFilter{Tags: []string{"Funny", "cat"}}, "", 10)
	if got := ids(res); len(got) != 2 || !slices.Contains(got, both.ImageId) || !slices.Contains(got, video.ImageId) {
		t.Fatalf("tag filter: got %v", got)
	}
	img := entity.ImageMetadataType
	res, _ = hybrid(t, acct, "cat", unitVector(1), entity.SearchFilter{Type: &img, Tags: []string{"funny"}}, "", 10)
	if got := ids(res); len(got) != 1 || got[0] != both.ImageId {
		t.Fatalf("tag and type filter: got %v", got)
	}

	listed, _, err := testMetadata.GetByAccountIdOrderByCreated(context.Background(), []uuid.UUID{uuid.MustParse(acct)},
		entity.SearchFilter{Tags: []string{"funny"}}, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(listed); !slices.Equal(got, []uuid.UUID{video.ImageId, both.ImageId}) {
		t.Fatalf("listing by created: got %v", got)
	}
}

// The listing by creation time pages through memes created at the same time
// without skipping or repeating one: the id breaks ties.
func TestMetadata_ListByCreated_SameCreatedPagesOnce(t *testing.T) {
	resetState(t)
	acct := accountID("ad005")
	var want []uuid.UUID
	for i := range 7 {
		want = append(want, saveMeme(t, acct, i, withCreated(42)).ImageId)
	}
	var got []uuid.UUID
	var key entity.Cursor
	for range 5 {
		res, next, err := testMetadata.GetByAccountIdOrderByCreated(context.Background(), []uuid.UUID{uuid.MustParse(acct)},
			entity.SearchFilter{}, key, 3)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, ids(res)...)
		if len(res) < 3 {
			break
		}
		key = next
	}
	slices.SortFunc(want, func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) })
	slices.SortFunc(got, func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) })
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// Duplicates by embedding: the threshold is on the (1+cos)/2 scale, a video
// matches on its best slice, excluded ids are left out, and only memes of the
// asked type match: the image and the video below share a vector, yet neither
// is a duplicate of the other.
func TestMetadata_DuplicatesByEmbedding(t *testing.T) {
	resetState(t)
	acct := accountID("ad006")
	accounts := []uuid.UUID{uuid.MustParse(acct)}
	near := saveMeme(t, acct, 1, withEmbeddings(unitVector(1)))
	saveMeme(t, acct, 2, withEmbeddings(unitVector(2)))
	video := saveMeme(t, acct, 3, withType(entity.VideoMetadataType), withEmbeddings(unitVector(3), unitVector(1)))

	find := func(memeType entity.MetadataType, threshold float64, exclude []uuid.UUID, k int) []uuid.UUID {
		res, err := testMetadata.GetDuplicatesByEmbeddingOrderByImageId(context.Background(), accounts,
			memeType, embeddingOf(unitVector(1)), exclude, threshold, k)
		if err != nil {
			t.Fatal(err)
		}
		return ids(res)
	}
	if got := find(entity.ImageMetadataType, 0.95, nil, 30); !slices.Equal(got, []uuid.UUID{near.ImageId}) {
		t.Fatalf("images, threshold 0.95: got %v, want only the image %v", got, near.ImageId)
	}
	if got := find(entity.VideoMetadataType, 0.95, nil, 30); !slices.Equal(got, []uuid.UUID{video.ImageId}) {
		t.Fatalf("videos, threshold 0.95: got %v, want only the video %v", got, video.ImageId)
	}
	// An orthogonal vector scores (1+0)/2 = 0.5.
	if got := find(entity.ImageMetadataType, 0.49, nil, 30); len(got) != 2 || slices.Contains(got, video.ImageId) {
		t.Fatalf("images, threshold 0.49: got %v, want both images and not the video", got)
	}
	if got := find(entity.ImageMetadataType, 0.95, []uuid.UUID{near.ImageId}, 30); len(got) != 0 {
		t.Fatalf("images, the match excluded: got %v", got)
	}
	if got := find(entity.ImageMetadataType, 0.49, nil, 1); len(got) != 1 {
		t.Fatalf("k = 1: got %v", got)
	}
}

func TestMetadata_DuplicatesByHash_EmptyHashMatchesNothing(t *testing.T) {
	resetState(t)
	acct := accountID("ad007")
	accounts := []uuid.UUID{uuid.MustParse(acct)}
	a := saveMeme(t, acct, 1, withHash("abc"))
	saveMeme(t, acct, 2)

	res, err := testMetadata.GetDuplicatesByHash(context.Background(), accounts, "", nil, 10)
	if err != nil || len(res) != 0 {
		t.Fatalf("empty hash: got %v, %v", ids(res), err)
	}
	res, err = testMetadata.GetDuplicatesByHash(context.Background(), accounts, "abc", nil, 10)
	if err != nil || len(res) != 1 || res[0].ImageId != a.ImageId {
		t.Fatalf("hash abc: got %v, %v", ids(res), err)
	}
}

// Renaming a tag into one a meme has already keeps it once.
func TestMetadata_RenameAndRemoveTag(t *testing.T) {
	resetState(t)
	acct := accountID("ad008")
	ab := saveMeme(t, acct, 1, withTags("a", "b"))
	ac := saveMeme(t, acct, 2, withTags("a", "c"))
	ctx := context.Background()

	if err := testMetadata.RenameTag(ctx, "a", "b"); err != nil {
		t.Fatal(err)
	}
	if got := memeDoc(t, acct, ab.ImageId.String()).Tags; !slices.Equal(got, []string{"b"}) {
		t.Fatalf("rename into an existing tag: %v", got)
	}
	got := memeDoc(t, acct, ac.ImageId.String()).Tags
	slices.Sort(got)
	if !slices.Equal(got, []string{"b", "c"}) {
		t.Fatalf("rename: %v", got)
	}
	if err := testMetadata.RemoveTag(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	if got := memeDoc(t, acct, ab.ImageId.String()).Tags; len(got) != 0 {
		t.Fatalf("remove: %v", got)
	}
}

func TestMetadata_ListUntagged_RandomAndDeleteByAccount(t *testing.T) {
	resetState(t)
	acct := accountID("ad009")
	accounts := []uuid.UUID{uuid.MustParse(acct)}
	ctx := context.Background()
	untagged := saveMeme(t, acct, 1)
	saveMeme(t, acct, 2, withTags("x"))
	video := saveMeme(t, acct, 3, withTags("x"), withType(entity.VideoMetadataType))

	account := uuid.MustParse(acct)
	listed, _, err := testMetadata.List(ctx, entity.ListFilter{AccountId: &account, Untagged: true}, "", 10)
	if err != nil || len(listed) != 1 || listed[0].ImageId != untagged.ImageId {
		t.Fatalf("untagged: got %v, %v", ids(listed), err)
	}

	vid := entity.VideoMetadataType
	random, err := testMetadata.GetRandom(ctx, accounts, &vid)
	if err != nil || random == nil || random.ImageId != video.ImageId {
		t.Fatalf("random video: got %+v, %v", random, err)
	}
	if random.EmbeddingList == nil || len(random.EmbeddingList[0].Data) != mockEmbeddingDimensions {
		t.Fatalf("random video: embeddings not read back: %+v", random.EmbeddingList)
	}

	if err := testMetadata.DeleteByAccountId(ctx, accounts); err != nil {
		t.Fatal(err)
	}
	if random, err := testMetadata.GetRandom(ctx, accounts, nil); err != nil || random != nil {
		t.Fatalf("after delete: got %+v, %v", random, err)
	}
}

// A meme read, saved back and renamed a tag of keeps its vectors.
func TestMetadata_ReadAndSaveBack_KeepsVectors(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	acct := accountID("ad00a")
	accounts := []uuid.UUID{uuid.MustParse(acct)}
	m := saveMeme(t, acct, 7, withTags("old"), withType(entity.VideoMetadataType),
		withEmbeddings(unitVector(7), unitVector(8)))

	read := memeDoc(t, acct, m.ImageId.String())
	for i, e := range read.EmbeddingList {
		if len(e.Data) != mockEmbeddingDimensions {
			t.Fatalf("read: embedding %d has %d values, want %d", i, len(e.Data), mockEmbeddingDimensions)
		}
	}
	read.Result = "edited"
	if err := testMetadata.SaveIfUnchanged(ctx, read); err != nil {
		t.Fatalf("save back: %v", err)
	}
	if err := testMetadata.RenameTag(ctx, "old", "new"); err != nil {
		t.Fatal(err)
	}

	after := memeDoc(t, acct, m.ImageId.String())
	if len(after.EmbeddingList) != 2 {
		t.Fatalf("after save: %d embeddings, want 2", len(after.EmbeddingList))
	}
	for i, e := range after.EmbeddingList {
		if len(e.Data) != mockEmbeddingDimensions {
			t.Fatalf("after save: embedding %d has %d values, want %d", i, len(e.Data), mockEmbeddingDimensions)
		}
	}
	dups, err := testMetadata.GetDuplicatesByEmbeddingOrderByImageId(ctx, accounts, entity.VideoMetadataType,
		embeddingOf(unitVector(8)), nil, 0.95, 5)
	if err != nil || len(dups) != 1 || dups[0].ImageId != m.ImageId {
		t.Fatalf("vector search after save: got %v, %v", ids(dups), err)
	}
}

// Saving an embedding without its vector is refused, so a meme read
// without them can't overwrite its stored vectors.
func TestMetadata_Save_EmbeddingWithoutVector_Refused(t *testing.T) {
	resetState(t)
	ctx := context.Background()
	acct := accountID("ad00b")
	m := saveMeme(t, acct, 1)
	m.EmbeddingList = append(m.EmbeddingList, entity.EmbeddingItem{Model: "test", Type: "image"})
	if err := testMetadata.Save(ctx, m); !errors.Is(err, storage.ErrEmbeddingWithoutVector) {
		t.Fatalf("save: err = %v, want ErrEmbeddingWithoutVector", err)
	}
	if got := memeDoc(t, acct, m.ImageId.String()); len(got.EmbeddingList) != 1 || len(got.EmbeddingList[0].Data) == 0 {
		t.Fatalf("stored meme changed: %+v", got.EmbeddingList)
	}
}

// Hybrid search pages by position: the cursor is the number of hits already
// returned, an offset past the end gives an empty page without a cursor, and a
// cursor it can't read starts over.
func TestMetadata_HybridSearch_OffsetCursor(t *testing.T) {
	resetState(t)
	acct := accountID("ad00c")
	for i := range 7 {
		saveMeme(t, acct, i, withText("a cat sitting"))
	}

	first, next := hybrid(t, acct, "cat", unitVector(1), entity.SearchFilter{}, "", 3)
	if len(first) != 3 || next != "3" {
		t.Fatalf("first page: %d hits, cursor %q; want 3 and \"3\"", len(first), next)
	}
	second, next := hybrid(t, acct, "cat", unitVector(1), entity.SearchFilter{}, next, 3)
	if len(second) != 3 || next != "6" {
		t.Fatalf("second page: %d hits, cursor %q; want 3 and \"6\"", len(second), next)
	}
	for _, id := range ids(second) {
		if slices.Contains(ids(first), id) {
			t.Fatalf("meme %s on both pages", id)
		}
	}
	if past, next := hybrid(t, acct, "cat", unitVector(1), entity.SearchFilter{}, "1000", 3); len(past) != 0 || next != "" {
		t.Fatalf("past the end: %d hits, cursor %q; want none", len(past), next)
	}
	for _, bad := range []entity.Cursor{"-5", "0.0083:1dc30e6d-2ff7-400a-83b9-b876478134ba", "x"} {
		if again, _ := hybrid(t, acct, "cat", unitVector(1), entity.SearchFilter{}, bad, 3); !slices.Equal(ids(again), ids(first)) {
			t.Fatalf("cursor %q: got %v, want the first page %v", bad, ids(again), ids(first))
		}
	}
}

// The newest-first listing's cursor is "<created>:<image id>" of the last
// meme of the page.
func TestMetadata_ListByCreated_CursorFormat(t *testing.T) {
	resetState(t)
	acct := accountID("ad00d")
	saveMeme(t, acct, 1)
	older := saveMeme(t, acct, 0)
	res, next, err := testMetadata.GetByAccountIdOrderByCreated(context.Background(), []uuid.UUID{uuid.MustParse(acct)},
		entity.SearchFilter{}, "", 2)
	if err != nil {
		t.Fatal(err)
	}
	if want := entity.Cursor(fmt.Sprintf("%d:%s", older.Created, older.ImageId)); len(res) != 2 || next != want {
		t.Fatalf("cursor %q, want %q", next, want)
	}
}
