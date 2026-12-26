package functional_test

import (
	"context"
	"log/slog"
	"reflect"
	"testing"

	"github.com/fikohc/memelo/storage-service/conf"
	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/storage"
	"github.com/go-playground/validator/v10"
	"github.com/google/uuid"
)

// The copy from Elasticsearch to Postgres keeps every field of every meme,
// and can run twice. Runs with TEST_METADATA_BACKEND=elastic.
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

	db, err := storage.NewGormDb(testCfg)
	if err != nil {
		t.Fatal(err)
	}
	pg := storage.NewPostgresMetadataStorage(testCfg, db, validator.New(validator.WithRequiredStructEnabled()))
	for run := range 2 {
		if err := storage.CopyMetadata(ctx, testMetadata, pg, slog.Default()); err != nil {
			t.Fatalf("copy run %d: %v", run, err)
		}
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
