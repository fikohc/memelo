package action

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/service/job"
	"github.com/fikohc/memelo/storage-service/storage"
	"github.com/google/uuid"
	"go.uber.org/fx"
)

// Status is the progress of an action job.
type Status struct {
	JobId  uuid.UUID
	Action string
	Status entity.JobStatus
	Error  string
	// Listed counts the children created so far.
	Listed int
	// Exhausted: every child is created.
	Exhausted bool
	Children  ChildCounts
}

// ChildCounts counts an action job's children by outcome.
type ChildCounts struct {
	Total      int
	Unfinished int
	Done       int
	Duplicate  int
	Failed     int
}

type Service interface {
	// Start validates the body with the action of name and submits its job.
	Start(ctx context.Context, name string, body json.RawMessage) (uuid.UUID, error)
	Status(ctx context.Context, id uuid.UUID) (*Status, error)
	// Names lists the registered actions.
	Names() []string
}

type serviceImpl struct {
	engine  job.Engine
	actions *Registry
	counter ChildCounter
}

func (s *serviceImpl) Names() []string { return s.actions.Names() }

func (s *serviceImpl) Start(ctx context.Context, name string, body json.RawMessage) (uuid.UUID, error) {
	a := s.actions.Get(name)
	if a == nil {
		return uuid.Nil, fmt.Errorf("%w: %s", ErrUnknownAction, name)
	}
	if len(body) == 0 {
		body = json.RawMessage("{}")
	}
	params, err := a.Params(ctx, body)
	if err != nil {
		return uuid.Nil, err
	}
	j := entity.Job{
		Id:     uuid.New(),
		Type:   entity.JobTypeAction,
		Params: entity.JobParams{Action: &entity.ActionParams{Name: name, Params: params}},
	}
	stored, _, err := s.engine.Submit(ctx, job.NewJob{Job: j})
	if err != nil {
		return uuid.Nil, err
	}
	return stored.Id, nil
}

func (s *serviceImpl) Status(ctx context.Context, id uuid.UUID) (*Status, error) {
	j, err := s.engine.Get(ctx, id)
	if errors.Is(err, job.ErrJobNotFound) || (err == nil && j.Type != entity.JobTypeAction) {
		return nil, fmt.Errorf("%w: %s", ErrJobNotFound, id)
	}
	if err != nil {
		return nil, err
	}
	counts, err := s.counter.CountChildren(ctx, id)
	if err != nil {
		return nil, err
	}
	st := &Status{JobId: j.Id, Status: j.Status, Error: j.Error}
	if j.Params.Action != nil {
		st.Action = j.Params.Action.Name
	}
	if d := j.Data.Action; d != nil {
		st.Listed, st.Exhausted = d.Listed, d.Exhausted
	}
	for status, c := range counts {
		st.Children.Total += c
		switch status {
		case entity.JobStatusDone:
			st.Children.Done += c
		case entity.JobStatusDuplicate:
			st.Children.Duplicate += c
		case entity.JobStatusFailed:
			st.Children.Failed += c
		default:
			st.Children.Unfinished += c
		}
	}
	return st, nil
}

func NewService(engine job.Engine, actions *Registry, counter ChildCounter) Service {
	return &serviceImpl{engine: engine, actions: actions, counter: counter}
}

func jobState(constructor any) fx.Option {
	return fx.Provide(fx.Annotate(constructor, fx.ResultTags(`group:"job_states"`)))
}

// Module is the generic part of actions: the registry, the service and the
// states of action jobs. Actions themselves are registered with Provide.
func Module() fx.Option {
	return fx.Options(
		fx.Provide(newRegistryFx),
		fx.Provide(func(s storage.JobStorage) ChildCounter { return s }),
		fx.Provide(NewService),
		jobState(NewNewState),
		jobState(NewSpawningState),
		jobState(NewWaitingState),
	)
}
