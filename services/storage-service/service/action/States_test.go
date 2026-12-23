package action

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"testing"

	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/service/job"
	"github.com/google/uuid"
)

// fakeAction lists total children, keyed by their number.
type fakeAction struct {
	total  int
	limits []int
}

func (a *fakeAction) Name() string { return "fake" }
func (a *fakeAction) Params(context.Context, json.RawMessage) (json.RawMessage, error) {
	return json.RawMessage("{}"), nil
}
func (a *fakeAction) Next(_ context.Context, _ json.RawMessage, cursor string, limit int) ([]Child, string, error) {
	a.limits = append(a.limits, limit)
	from := 0
	if cursor != "" {
		from, _ = strconv.Atoi(cursor)
	}
	var out []Child
	for i := from; i < a.total && len(out) < limit; i++ {
		out = append(out, Child{Key: fmt.Sprint(i), Job: entity.Job{Type: entity.JobTypeRecomputeItem}})
	}
	next := from + len(out)
	if next >= a.total {
		return out, "", nil
	}
	return out, strconv.Itoa(next), nil
}

type fakeCounter map[entity.JobStatus]int

func (c fakeCounter) CountChildren(context.Context, uuid.UUID) (map[entity.JobStatus]int, error) {
	return c, nil
}

func actionJob() *entity.Job {
	return &entity.Job{Id: uuid.New(), Type: entity.JobTypeAction, Status: entity.JobStatusSpawning,
		Params: entity.JobParams{Action: &entity.ActionParams{Name: "fake"}}}
}

func spawn(t *testing.T, a *fakeAction, counts fakeCounter, j *entity.Job) []entity.Job {
	t.Helper()
	reg, err := NewRegistry([]Action{a})
	if err != nil {
		t.Fatal(err)
	}
	s := &spawningState{actions: reg, counter: counts, window: 3, log: discard()}
	var created []entity.Job
	jc := job.NewTestJobContext(j, func(_ context.Context, children []entity.Job) error {
		created = append(created, children...)
		return nil
	})
	if _, err := s.Run(context.Background(), jc); err != nil {
		t.Fatalf("spawn: %v", err)
	}
	return created
}

func TestSpawning_FillsWindowAndResumesFromCursor(t *testing.T) {
	a := &fakeAction{total: 5}
	j := actionJob()

	first := spawn(t, a, fakeCounter{entity.JobStatusNew: 1, entity.JobStatusDone: 7}, j)
	if len(first) != 2 || a.limits[0] != 2 {
		t.Fatalf("created %d with limit %v, want 2: the window of 3 less 1 unfinished", len(first), a.limits)
	}
	if first[0].Id != uuid.NewSHA1(j.Id, []byte("0")) {
		t.Errorf("child id is not derived from the parent and the key")
	}
	if d := j.Data.Action; d.Listed != 2 || d.Cursor != "2" || d.Exhausted {
		t.Fatalf("progress = %+v", d)
	}

	rest := spawn(t, a, fakeCounter{}, j)
	if len(rest) != 3 || rest[0].Id != uuid.NewSHA1(j.Id, []byte("2")) {
		t.Fatalf("resumed with %d children, want the 3 after the cursor", len(rest))
	}
	if d := j.Data.Action; d.Listed != 5 || !d.Exhausted {
		t.Fatalf("progress = %+v, want exhausted", d)
	}
	if more := spawn(t, a, fakeCounter{}, j); len(more) != 0 {
		t.Fatalf("an exhausted action created %d more", len(more))
	}
}

func TestSpawning_FullWindow_CreatesNothing(t *testing.T) {
	a := &fakeAction{total: 5}
	if got := spawn(t, a, fakeCounter{entity.JobStatusTagging: 3}, actionJob()); len(got) != 0 || len(a.limits) != 0 {
		t.Fatalf("created %d, asked %v: want nothing with a full window", len(got), a.limits)
	}
}

func TestWaiting_Decisions(t *testing.T) {
	cases := []struct {
		name      string
		exhausted bool
		counts    fakeCounter
		want      string
	}{
		{"all done", true, fakeCounter{entity.JobStatusDone: 4, entity.JobStatusFailed: 1}, "next"},
		{"exhausted, children running", true, fakeCounter{entity.JobStatusSaving: 1}, "wait"},
		{"more, window has room", false, fakeCounter{entity.JobStatusNew: 2, entity.JobStatusDone: 9}, "spawn"},
		{"more, window full", false, fakeCounter{entity.JobStatusNew: 3}, "wait"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			j := actionJob()
			j.Data.Action = &entity.ActionData{Exhausted: tc.exhausted}
			s := &waitingState{counter: tc.counts, window: 3}
			out, err := s.Done(context.Background(), job.NewTestJobContext(j, nil))
			if err != nil {
				t.Fatal(err)
			}
			want := map[string]job.Outcome{"next": job.Next(), "wait": job.Wait(), "spawn": job.Goto(entity.JobStatusSpawning)}[tc.want]
			if out != want {
				t.Fatalf("outcome = %+v, want %s", out, tc.want)
			}
		})
	}
}

func TestNewRegistry_DuplicateName_Fails(t *testing.T) {
	if _, err := NewRegistry([]Action{&fakeAction{}, &fakeAction{}}); err == nil {
		t.Fatal("want an error for two actions of one name")
	}
}

func discard() *slog.Logger { return slog.New(slog.DiscardHandler) }
