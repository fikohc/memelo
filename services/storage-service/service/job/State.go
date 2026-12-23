// Package job runs storage-service's persistent jobs as state machines.
//
// A job's status is its current state. Each (job type, media type, status)
// has one State: a LocalState runs in-process under the job's lease and
// returns the next status; a RemoteState sends requests to another service,
// the job waits without a lease, and the state decides once its responses
// arrived. The Engine owns transitions, persistence, leases, retries and the
// request outbox/inbox; states hold no database or Kafka logic.
package job

import (
	"context"
	"errors"
	"fmt"

	"github.com/fikohc/memelo/storage-service/entity"
)

// StateSpec says which jobs a state handles.
type StateSpec struct {
	Status entity.JobStatus
	Types  []entity.JobType
	// Media lists the media types handled; empty means jobs without media
	// (actions).
	Media []entity.MetadataType
}

type State interface {
	Spec() StateSpec
	// Applies is false when the status does not apply to the job, e.g. by
	// its options; the job then moves on to the next status of its flow.
	Applies(job *entity.Job) bool
}

// LocalState runs in-process under the job's lease.
type LocalState interface {
	State
	Run(ctx context.Context, jc *JobContext) (Outcome, error)
}

// RemoteState sends requests to another service and waits for their
// responses. Send is called once when the job enters the status; OnResponse
// for each successful response; Done once no request is outstanding.
type RemoteState interface {
	State
	Send(ctx context.Context, jc *JobContext) ([]OutboundRequest, error)
	OnResponse(ctx context.Context, jc *JobContext, req *entity.JobRequest) error
	Done(ctx context.Context, jc *JobContext) (Outcome, error)
}

// OutboundRequest is a request a RemoteState sends. Kind tells the requests
// of one status apart.
type OutboundRequest struct {
	Kind    string
	Payload entity.FfmpegRequest
}

// Outcome is what a state decided.
type Outcome struct {
	next entity.JobStatus
	wait bool
}

// Next moves the job to the next status of its flow.
func Next() Outcome { return Outcome{} }

// Goto moves the job to status, usually a terminal one.
func Goto(status entity.JobStatus) Outcome { return Outcome{next: status} }

// Wait keeps the job in its status until it is woken up (RemoteState.Done only).
func Wait() Outcome { return Outcome{wait: true} }

// JobContext is a state's view of its job. States change Job.Data and
// Job.Result; the engine persists them with the transition.
type JobContext struct {
	Job        *entity.Job
	checkpoint func(ctx context.Context, children []entity.Job) error
}

// Checkpoint persists Job.Data now, together with new child jobs, in the
// middle of a long state. Children are inserted unless their id exists, run
// as soon as they are stored and wake this job when they finish.
func (jc *JobContext) Checkpoint(ctx context.Context, children ...entity.Job) error {
	return jc.checkpoint(ctx, children)
}

// NewTestJobContext is a JobContext whose checkpoint calls checkpoint, for
// unit tests of states.
func NewTestJobContext(j *entity.Job, checkpoint func(ctx context.Context, children []entity.Job) error) *JobContext {
	return &JobContext{Job: j, checkpoint: checkpoint}
}

type permanentError struct{ err error }

func (e permanentError) Error() string { return e.err.Error() }
func (e permanentError) Unwrap() error { return e.err }

// Permanent marks an error retrying can't fix: the job fails at once.
func Permanent(err error) error { return permanentError{err: err} }

// Permanentf is Permanent(fmt.Errorf(format, args...)).
func Permanentf(format string, args ...any) error { return Permanent(fmt.Errorf(format, args...)) }

func isPermanent(err error) bool {
	var p permanentError
	return errors.As(err, &p)
}
