package job

import (
	"fmt"

	"github.com/fikohc/memelo/telegram-service/entity"
	"go.uber.org/fx"
)

// Sources are the job sources; every source runs the same flow.
var Sources = []entity.JobSource{entity.JobSourceTelegramFile, entity.JobSourceYoutube}

// flow is the order of statuses every job goes through; a state may Goto
// FAILED (permanent error) from anywhere.
var flow = []entity.JobStatus{
	entity.JobStatusNew,
	entity.JobStatusDownloading,
	entity.JobStatusStoring,
	entity.JobStatusReplying,
	entity.JobStatusDone,
}

type stateKey struct {
	source entity.JobSource
	status entity.JobStatus
}

// Registry maps (source, status) to the state that runs it.
type Registry struct {
	states map[stateKey]State
}

type RegistryParams struct {
	fx.In

	States []State `group:"telegram_job_states"`
}

// NewRegistry fails when a non-terminal status of the flow has no state for
// some source, or two.
func NewRegistry(p RegistryParams) (*Registry, error) {
	r := &Registry{states: map[stateKey]State{}}
	for _, s := range p.States {
		switch s.(type) {
		case LocalState, RemoteState:
		default:
			return nil, fmt.Errorf("job: state %T is neither local nor remote", s)
		}
		spec := s.Spec()
		for _, src := range spec.Sources {
			key := stateKey{src, spec.Status}
			if prev, dup := r.states[key]; dup {
				return nil, fmt.Errorf("job: two states for %s/%s: %T and %T", src, spec.Status, prev, s)
			}
			r.states[key] = s
		}
	}
	for _, src := range Sources {
		for _, status := range flow {
			if status.Terminal() {
				continue
			}
			if _, ok := r.states[stateKey{src, status}]; !ok {
				return nil, fmt.Errorf("job: no state for %s/%s", src, status)
			}
		}
	}
	return r, nil
}

func (r *Registry) lookup(j *entity.Job) (State, error) {
	s, ok := r.states[stateKey{j.Source, j.Status}]
	if !ok {
		return nil, fmt.Errorf("job: no state for %s/%s", j.Source, j.Status)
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
