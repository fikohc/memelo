package job

import (
	"context"
	"errors"
	"fmt"

	"github.com/fikohc/memelo/webapp/entity"
)

// StateSpec names the status a state runs. Both job types run the same
// states; a state reads the job's type where they differ.
type StateSpec struct {
	Status entity.JobStatus
}

// State is the work of one status. Register a LocalState or a RemoteState
// with fx group "webapp_job_states".
type State interface {
	Spec() StateSpec
}

// LocalState runs in-process under the job's lease.
type LocalState interface {
	State
	Run(ctx context.Context, j *entity.Job) (Outcome, error)
}

// RemoteState sends one request to another service; the job waits for its
// response without a lease, then OnResponse decides where it goes.
type RemoteState interface {
	State
	Kind() entity.RequestKind
	OnResponse(ctx context.Context, j *entity.Job, resp *entity.JobResponse) (Outcome, error)
}

type outcomeKind int

const (
	outcomeNext outcomeKind = iota
	outcomeGoto
)

// Outcome is where a job goes after a state ran.
type Outcome struct {
	kind outcomeKind
	to   entity.JobStatus
}

// Next moves the job to the next status of its flow.
func Next() Outcome { return Outcome{kind: outcomeNext} }

// Goto moves the job to status.
func Goto(status entity.JobStatus) Outcome { return Outcome{kind: outcomeGoto, to: status} }

// permanentError fails the job at once instead of retrying the state.
type permanentError struct{ err error }

func (e *permanentError) Error() string { return e.err.Error() }
func (e *permanentError) Unwrap() error { return e.err }

// Permanentf returns an error that fails the job without retries.
func Permanentf(format string, args ...any) error {
	return &permanentError{err: fmt.Errorf(format, args...)}
}

func isPermanent(err error) bool {
	var p *permanentError
	return errors.As(err, &p)
}
