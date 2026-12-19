package functional_test //nolint

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/storage"
	"github.com/google/uuid"
)

// The jobs of these tests wait (waiting = true, no deadline), so the app's
// engine never claims them.

func waitingJob(typ entity.JobType, params entity.JobParams) *entity.Job {
	return &entity.Job{
		Id:        uuid.New(),
		Type:      typ,
		MediaType: entity.ImageMetadataType,
		Status:    entity.JobStatusNew,
		Waiting:   true,
		RunAfter:  time.Now(),
		AccountId: uuid.New(),
		Params:    params,
	}
}

func paramsRows(t *testing.T, table string, jobId uuid.UUID) int {
	t.Helper()
	var n int
	queries := map[string]string{
		"create_meme_params":  `SELECT count(*) FROM create_meme_params WHERE job_id = $1`,
		"update_media_params": `SELECT count(*) FROM update_media_params WHERE job_id = $1`,
		"recompute_params":    `SELECT count(*) FROM recompute_params WHERE job_id = $1`,
	}
	if err := testDb.QueryRow(queries[table], jobId).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

func TestJobParams_StoredInTableOfType_LoadedOnEveryRead(t *testing.T) {
	ctx := context.Background()
	target := uuid.New()
	create := waitingJob(entity.JobTypeCreateMeme, entity.JobParams{
		CreateMeme: &entity.CreateMemeParams{InputS3Path: "caller/in.jpg"},
	})
	update := waitingJob(entity.JobTypeUpdateMedia, entity.JobParams{
		UpdateMedia: &entity.UpdateMediaParams{TargetImageId: target, Field: entity.MediaFieldThumbnail, InputS3Path: "caller/thumb.png"},
	})
	recompute := waitingJob(entity.JobTypeRecomputeBatch, entity.JobParams{
		Recompute: &entity.RecomputeParams{
			RecomputeJobOptions: entity.RecomputeJobOptions{ComputeEmbedding: true, IncludeManualEdited: true},
			Query:               map[string]any{"term": map[string]any{"type": "image"}},
		},
	})
	for _, j := range []*entity.Job{create, update, recompute} {
		if _, created, err := testJobs.Create(ctx, j); err != nil || !created {
			t.Fatalf("create %s: created = %v, err = %v", j.Type, created, err)
		}
	}
	if paramsRows(t, "create_meme_params", create.Id) != 1 || paramsRows(t, "update_media_params", update.Id) != 1 ||
		paramsRows(t, "recompute_params", recompute.Id) != 1 {
		t.Fatal("each job must have one row in the params table of its type")
	}
	if paramsRows(t, "recompute_params", create.Id) != 0 || paramsRows(t, "create_meme_params", update.Id) != 0 {
		t.Fatal("a job must have no rows in the params tables of other types")
	}

	got, err := testJobs.Get(ctx, create.Id)
	if err != nil || got.Params.CreateMeme == nil || got.Params.CreateMeme.InputS3Path != "caller/in.jpg" ||
		got.Params.UpdateMedia != nil || got.Params.Recompute != nil {
		t.Fatalf("get create = %+v, err = %v", got.Params, err)
	}

	leased, err := testJobs.TryLease(ctx, update.Id, ownerA, held)
	if err != nil || leased == nil {
		t.Fatalf("lease update: %v, %v", leased, err)
	}
	u := leased.Params.UpdateMedia
	if u == nil || u.TargetImageId != target || u.Field != entity.MediaFieldThumbnail || u.InputS3Path != "caller/thumb.png" {
		t.Fatalf("leased update params = %+v", u)
	}
	owned, err := testJobs.GetOwned(ctx, update.Id, ownerA)
	if err != nil || owned == nil || owned.Params.UpdateMedia == nil {
		t.Fatalf("get owned update = %+v, err = %v", owned, err)
	}

	again, created, err := testJobs.Create(ctx, waitingJob(entity.JobTypeRecomputeBatch, entity.JobParams{Recompute: &entity.RecomputeParams{}}))
	if err != nil || !created || again.Params.Recompute == nil {
		t.Fatalf("create second batch: created = %v, err = %v", created, err)
	}
	stored, err := testJobs.Get(ctx, recompute.Id)
	if err != nil {
		t.Fatalf("get recompute: %v", err)
	}
	r := stored.Params.Recompute
	if r == nil || !r.ComputeEmbedding || !r.IncludeManualEdited || r.ComputeExtractor || r.TargetImageId != nil ||
		r.Query["term"] == nil {
		t.Fatalf("recompute params = %+v", r)
	}
}

func TestJobParams_SameIdTwice_KeepsFirstParams(t *testing.T) {
	ctx := context.Background()
	first := waitingJob(entity.JobTypeCreateMeme, entity.JobParams{CreateMeme: &entity.CreateMemeParams{InputS3Path: "first.jpg"}})
	if _, created, err := testJobs.Create(ctx, first); err != nil || !created {
		t.Fatalf("create: created = %v, err = %v", created, err)
	}
	second := *first
	second.Params = entity.JobParams{CreateMeme: &entity.CreateMemeParams{InputS3Path: "second.jpg"}}
	got, created, err := testJobs.Create(ctx, &second)
	if err != nil || created {
		t.Fatalf("second create: created = %v, err = %v", created, err)
	}
	if got.Params.CreateMeme == nil || got.Params.CreateMeme.InputS3Path != "first.jpg" {
		t.Fatalf("params = %+v, want the first job's", got.Params.CreateMeme)
	}
}

func TestJobParams_MismatchedParams_Rejected(t *testing.T) {
	ctx := context.Background()
	cases := map[string]*entity.Job{
		"none":         waitingJob(entity.JobTypeCreateMeme, entity.JobParams{}),
		"other type":   waitingJob(entity.JobTypeUpdateMedia, entity.JobParams{CreateMeme: &entity.CreateMemeParams{InputS3Path: "x"}}),
		"two types":    waitingJob(entity.JobTypeRecomputeItem, entity.JobParams{Recompute: &entity.RecomputeParams{}, CreateMeme: &entity.CreateMemeParams{}}),
		"unknown type": waitingJob("unknown", entity.JobParams{Recompute: &entity.RecomputeParams{}}),
	}
	for name, j := range cases {
		t.Run(name, func(t *testing.T) {
			if _, _, err := testJobs.Create(ctx, j); !errors.Is(err, storage.ErrInvalidJobParams) {
				t.Fatalf("err = %v, want ErrInvalidJobParams", err)
			}
			if _, err := testJobs.Get(ctx, j.Id); !errors.Is(err, storage.ErrJobNotFound) {
				t.Fatalf("job must not be stored: %v", err)
			}
		})
	}
}

func TestJobParams_Children_GetOwnRowsAndAreListedWithTargets(t *testing.T) {
	ctx := context.Background()
	opts := entity.RecomputeJobOptions{ComputeExtractor: true}
	batch := newHeldJob(t)
	leased := lease(t, batch.Id, ownerA, held)

	targets := []uuid.UUID{uuid.New(), uuid.New()}
	children := make([]entity.Job, 0, len(targets))
	for _, target := range targets {
		children = append(children, entity.Job{
			Id: uuid.NewSHA1(batch.Id, target[:]), Type: entity.JobTypeRecomputeItem, MediaType: entity.ImageMetadataType,
			Status: entity.JobStatusNew, Waiting: true, RunAfter: time.Now(), ParentId: &batch.Id, AccountId: batch.AccountId,
			Params: entity.JobParams{Recompute: &entity.RecomputeParams{RecomputeJobOptions: opts, TargetImageId: &target}},
		})
	}
	if ok, err := testJobs.Write(ctx, storage.JobWrite{Job: leased, Owner: ownerA, Children: children}); err != nil || !ok {
		t.Fatalf("write children: ok = %v, err = %v", ok, err)
	}
	// A crash after the checkpoint re-inserts the same page: nothing changes.
	if ok, err := testJobs.Write(ctx, storage.JobWrite{Job: leased, Owner: ownerA, Children: children}); err != nil || !ok {
		t.Fatalf("write children again: ok = %v, err = %v", ok, err)
	}

	listed, err := testJobs.ListChildren(ctx, batch.Id)
	if err != nil || len(listed) != len(targets) {
		t.Fatalf("list children: %d, err = %v", len(listed), err)
	}
	seen := map[uuid.UUID]bool{}
	for _, c := range listed {
		p := c.Params.Recompute
		if p == nil || p.TargetImageId == nil || !p.ComputeExtractor || p.ComputeEmbedding {
			t.Fatalf("child %s params = %+v, want the batch's options and a target", c.Id, p)
		}
		seen[*p.TargetImageId] = true
		if paramsRows(t, "recompute_params", c.Id) != 1 {
			t.Fatalf("child %s must have one params row", c.Id)
		}
	}
	if len(seen) != len(targets) {
		t.Fatalf("targets = %v, want %v", seen, targets)
	}

	bad := []entity.Job{{Id: uuid.New(), Type: entity.JobTypeRecomputeItem, ParentId: &batch.Id, Waiting: true, RunAfter: time.Now()}}
	if _, err := testJobs.Write(ctx, storage.JobWrite{Job: leased, Owner: ownerA, Children: bad}); !errors.Is(err, storage.ErrInvalidJobParams) {
		t.Fatalf("child without params: err = %v, want ErrInvalidJobParams", err)
	}
}

func TestJobParams_PurgedWithJob(t *testing.T) {
	ctx := context.Background()
	j := waitingJob(entity.JobTypeCreateMeme, entity.JobParams{CreateMeme: &entity.CreateMemeParams{InputS3Path: "in.jpg"}})
	if _, _, err := testJobs.Create(ctx, j); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := testDb.Exec(`UPDATE job SET status = 'done', cleaned = true, updated_at = now() - interval '1 hour' WHERE id = $1`, j.Id); err != nil {
		t.Fatalf("finish job: %v", err)
	}
	if _, err := testJobs.Purge(ctx, time.Now()); err != nil {
		t.Fatalf("purge: %v", err)
	}
	if paramsRows(t, "create_meme_params", j.Id) != 0 {
		t.Fatal("params must be deleted with their job")
	}
}
