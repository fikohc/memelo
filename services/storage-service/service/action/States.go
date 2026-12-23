package action

import (
	"context"
	"log/slog"

	"github.com/fikohc/memelo/storage-service/conf"
	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/service/job"
	"github.com/google/uuid"
)

// ChildCounter counts the children of a job by status
// (storage.JobStorage.CountChildren).
type ChildCounter interface {
	CountChildren(ctx context.Context, parentId uuid.UUID) (map[entity.JobStatus]int, error)
}

func spec(status entity.JobStatus) job.StateSpec {
	return job.StateSpec{Status: status, Types: []entity.JobType{entity.JobTypeAction}}
}

func unfinished(counts map[entity.JobStatus]int) int {
	n := 0
	for status, c := range counts {
		if !status.Terminal() {
			n += c
		}
	}
	return n
}

func progress(j *entity.Job) *entity.ActionData {
	if j.Data.Action == nil {
		j.Data.Action = &entity.ActionData{}
	}
	return j.Data.Action
}

type newState struct{}

func (newState) Spec() job.StateSpec      { return spec(entity.JobStatusNew) }
func (newState) Applies(*entity.Job) bool { return true }
func (newState) Run(context.Context, *job.JobContext) (job.Outcome, error) {
	return job.Next(), nil
}

// spawningState creates the next page of children, as many as fit in the
// window, and stores them with the action's new cursor in one write.
type spawningState struct {
	actions *Registry
	counter ChildCounter
	window  int
	log     *slog.Logger
}

func (s *spawningState) Spec() job.StateSpec      { return spec(entity.JobStatusSpawning) }
func (s *spawningState) Applies(*entity.Job) bool { return true }
func (s *spawningState) Run(ctx context.Context, jc *job.JobContext) (job.Outcome, error) {
	j := jc.Job
	d := progress(j)
	if d.Exhausted {
		return job.Next(), nil
	}
	if j.Params.Action == nil {
		return job.Outcome{}, job.Permanentf("action job without params")
	}
	a := s.actions.Get(j.Params.Action.Name)
	if a == nil {
		return job.Outcome{}, job.Permanentf("%w: %s", ErrUnknownAction, j.Params.Action.Name)
	}

	counts, err := s.counter.CountChildren(ctx, j.Id)
	if err != nil {
		return job.Outcome{}, err
	}
	room := s.window - unfinished(counts)
	if room <= 0 {
		return job.Next(), nil
	}

	children, next, err := a.Next(ctx, j.Params.Action.Params, d.Cursor, room)
	if err != nil {
		return job.Outcome{}, err
	}
	jobs := make([]entity.Job, 0, len(children))
	for _, c := range children {
		cj := c.Job
		cj.Id = uuid.NewSHA1(j.Id, []byte(c.Key))
		jobs = append(jobs, cj)
	}
	d.Listed += len(jobs)
	d.Cursor = next
	d.Exhausted = next == ""
	if err := jc.Checkpoint(ctx, jobs...); err != nil {
		return job.Outcome{}, err
	}
	s.log.InfoContext(ctx, "Action children created", "jobId", j.Id, "action", a.Name(),
		"created", len(jobs), "listed", d.Listed, "exhausted", d.Exhausted)
	return job.Next(), nil
}

// waitingState waits without a lease; every finished child wakes the job.
// It goes back to SPAWNING once the window has room and the action has more,
// and is done once the action has none and every child is finished.
type waitingState struct {
	counter ChildCounter
	window  int
}

func (s *waitingState) Spec() job.StateSpec      { return spec(entity.JobStatusWaitingChildren) }
func (s *waitingState) Applies(*entity.Job) bool { return true }
func (s *waitingState) Send(context.Context, *job.JobContext) ([]job.OutboundRequest, error) {
	return nil, nil
}
func (s *waitingState) OnResponse(context.Context, *job.JobContext, *entity.JobRequest) error {
	return nil
}
func (s *waitingState) Done(ctx context.Context, jc *job.JobContext) (job.Outcome, error) {
	counts, err := s.counter.CountChildren(ctx, jc.Job.Id)
	if err != nil {
		return job.Outcome{}, err
	}
	open := unfinished(counts)
	switch exhausted := progress(jc.Job).Exhausted; {
	case exhausted && open == 0:
		return job.Next(), nil
	case !exhausted && open < s.window:
		return job.Goto(entity.JobStatusSpawning), nil
	default:
		return job.Wait(), nil
	}
}

func NewNewState() job.State { return newState{} }

func NewSpawningState(actions *Registry, counter ChildCounter, cfg *conf.Config) job.State {
	return &spawningState{actions: actions, counter: counter, window: cfg.Job.ActionWindow(), log: slog.With("state", "spawning")}
}

func NewWaitingState(counter ChildCounter, cfg *conf.Config) job.State {
	return &waitingState{counter: counter, window: cfg.Job.ActionWindow()}
}
