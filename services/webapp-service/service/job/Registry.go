package job

import (
	"fmt"

	"github.com/fikohc/memelo/webapp/entity"
	"go.uber.org/fx"
)

// flow is the order of statuses every job goes through, of both types; a
// state may Goto FAILED (permanent error) from anywhere.
var flow = []entity.JobStatus{
	entity.JobStatusNew,
	entity.JobStatusStoring,
	entity.JobStatusDone,
}

// Registry maps a status to the state that runs it.
type Registry struct {
	states map[entity.JobStatus]State
}

type RegistryParams struct {
	fx.In

	States []State `group:"webapp_job_states"`
}

// NewRegistry fails when a non-terminal status of the flow has no state, or two.
func NewRegistry(p RegistryParams) (*Registry, error) {
	r := &Registry{states: map[entity.JobStatus]State{}}
	for _, s := range p.States {
		switch s.(type) {
		case LocalState, RemoteState:
		default:
			return nil, fmt.Errorf("job: state %T is neither local nor remote", s)
		}
		status := s.Spec().Status
		if prev, dup := r.states[status]; dup {
			return nil, fmt.Errorf("job: two states for %s: %T and %T", status, prev, s)
		}
		r.states[status] = s
	}
	for _, status := range flow {
		if status.Terminal() {
			continue
		}
		if _, ok := r.states[status]; !ok {
			return nil, fmt.Errorf("job: no state for %s", status)
		}
	}
	return r, nil
}

func (r *Registry) lookup(j *entity.Job) (State, error) {
	s, ok := r.states[j.Status]
	if !ok {
		return nil, fmt.Errorf("job: no state for %s", j.Status)
	}
	return s, nil
}

// next is the status after status in the flow.
func next(status entity.JobStatus) (entity.JobStatus, error) {
	for i, s := range flow {
		if s == status && i+1 < len(flow) {
			return flow[i+1], nil
		}
	}
	return "", fmt.Errorf("job: no status after %s", status)
}
