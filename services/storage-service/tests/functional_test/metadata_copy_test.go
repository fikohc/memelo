package functional_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"reflect"
	"testing"

	"github.com/fikohc/memelo/storage-service/conf"
	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/storage"
	"github.com/go-playground/validator/v10"
	"github.com/google/uuid"
)

// The copy from Elasticsearch to Postgres keeps every field of every meme
// with a vector, skips memes without one, and can run twice. Runs with
// TEST_METADATA_BACKEND=elastic.
func TestMetadataCopy_ElasticToPostgres(t *testing.T) {
	if testMetadataBackend != conf.MetadataBackendElastic {
		t.Skip("needs the Elasticsearch backend as the source")
	}
	resetState(t)
	ctx := context.Background()
	if _, err := testDb.ExecContext(ctx, "TRUNCATE meme CASCADE"); err != nil {
		t.Fatal(err)
	}
	acct, other := accountID("c0001"), accountID("c0002")
	var saved []*entity.ElasticImageMetaData
	for i := range 7 {
		saved = append(saved, saveMeme(t, acct, i, withText("text"), withTags("a", "b"), withHash("h")))
	}
	video := saveMeme(t, other, 50, withType(entity.VideoMetadataType), withEmbeddings(unitVector(1), unitVector(2)))
	video.ResultData = &entity.Result{Caption: "cap", HasMusic: true}
	video.ResultPerVideoSlices = []entity.ResultPerVideoSlice{{SliceNumber: 1, SliceEndTime: 15, Result: entity.Result{OnScreenText: "x"}}}
	video.ImageSize = &entity.Sizes{Width: 640, Height: 480}
	video.Edited, video.TagsEdited = true, true
	if err := testMetadata.Save(ctx, video); err != nil {
		t.Fatal(err)
	}
	saved = append(saved, video)
	// An embedding without a vector is dropped; a meme with no vector at all
	// is not copied. Save refuses such memes, so they are written to the
	// index directly, as the documents that lost their vectors were.
	partial := saveMeme(t, acct, 60)
	partial.EmbeddingList = append(partial.EmbeddingList, entity.EmbeddingItem{Model: "test", Type: "image"})
	indexRawEs(t, partial)
	noVector := saveMeme(t, acct, 61, withEmbeddings())
	noVector.EmbeddingList = []entity.EmbeddingItem{{Model: "test", Type: "image"}}
	indexRawEs(t, noVector)

	db, err := storage.NewGormDb(testCfg)
	if err != nil {
		t.Fatal(err)
	}
	pg := storage.NewPostgresMetadataStorage(testCfg, db, validator.New(validator.WithRequiredStructEnabled()))
	source := testMetadata.(storage.MetadataSource)
	for run := range 2 {
		res, err := storage.CopyMetadata(ctx, source, pg, slog.Default())
		if err != nil {
			t.Fatalf("copy run %d: %v", run, err)
		}
		if res.Copied != len(saved)+1 || len(res.Skipped) != 1 || res.Skipped[0] != noVector.ImageId {
			t.Fatalf("copy run %d: copied %d, skipped %v; want %d and [%s]", run, res.Copied, res.Skipped, len(saved)+1, noVector.ImageId)
		}
	}
	if m, err := pg.GetById(ctx, []uuid.UUID{noVector.AccountId}, noVector.ImageId); err != nil || m != nil {
		t.Fatalf("meme without a vector copied: %+v, %v", m, err)
	}
	if m, err := pg.GetById(ctx, []uuid.UUID{partial.AccountId}, partial.ImageId); err != nil || m == nil || len(m.EmbeddingList) != 1 {
		t.Fatalf("meme with one vector: %+v, %v", m, err)
	}

	for _, want := range saved {
		accounts := []uuid.UUID{want.AccountId}
		fromEs, err := testMetadata.GetById(ctx, accounts, want.ImageId)
		if err != nil {
			t.Fatal(err)
		}
		fromPg, err := pg.GetById(ctx, accounts, want.ImageId)
		if err != nil || fromPg == nil {
			t.Fatalf("meme %s not in postgres: %v", want.ImageId, err)
		}
		fromEs.SeqNo, fromEs.PrimaryTerm, fromEs.Version, fromPg.Version = nil, nil, nil, nil
		if !reflect.DeepEqual(fromEs, fromPg) {
			t.Errorf("meme %s differs:\nelastic:  %+v\npostgres: %+v", want.ImageId, fromEs, fromPg)
		}
	}
}

// indexRawEs writes a meme document to the test index as it is, without the
// checks of the metadata storage.
func indexRawEs(t *testing.T, m *entity.ElasticImageMetaData) {
	t.Helper()
	body, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	res, err := testEsClient.Index(testEsMetadataIndex, bytes.NewReader(body),
		testEsClient.Index.WithDocumentID(m.ImageId.String()), testEsClient.Index.WithRefresh("true"))
	if err != nil {
		t.Fatalf("index meme %s: %v", m.ImageId, err)
	}
	defer res.Body.Close()
	if res.IsError() {
		t.Fatalf("index meme %s: %s", m.ImageId, res.Status())
	}
}
