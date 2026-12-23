// Package action runs actions: bulk jobs started by an HTTP call. An action
// job (entity.JobTypeAction) is a root job that creates child jobs page by
// page and waits for them, keeping at most job.ActionMaxInFlight unfinished:
//
//	NEW → SPAWNING → WAITING_CHILDREN → DONE
//
// What the children are is up to the Action. An action lives in a package of
// its own under service/actions and is registered with Provide; removing it
// is deleting that package and its line in app.Module.
package action

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/fikohc/memelo/storage-service/entity"
	"go.uber.org/fx"
)

var (
	// ErrUnknownAction: no action has the name.
	ErrUnknownAction = errors.New("unknown action")
	// ErrBadParams: the action refused its params. Actions wrap it.
	ErrBadParams = errors.New("bad action params")
	// ErrJobNotFound: no action job has the id.
	ErrJobNotFound = errors.New("action job not found")
)

// Action is one kind of bulk job.
type Action interface {
	// Name is the action's name in the URL, e.g. "compute-tags".
	Name() string
	// Params validates the HTTP body and returns the params the action job
	// stores. An error wrapping ErrBadParams is the caller's fault.
	Params(ctx context.Context, body json.RawMessage) (json.RawMessage, error)
	// Next returns up to limit children after cursor ("" for the first
	// page) and the cursor after them; next == "" means none are left.
	Next(ctx context.Context, params json.RawMessage, cursor string, limit int) (children []Child, next string, err error)
}

// Child is a job an action creates. Key is unique within one action job: the
// child's id derives from it, so a page created again after a crash creates
// nothing new. Id, ParentId, Status and the deadline are set by the engine.
type Child struct {
	Key string
	Job entity.Job
}

// Provide registers an action constructor.
func Provide(constructor any) fx.Option {
	return fx.Provide(fx.Annotate(constructor, fx.As(new(Action)), fx.ResultTags(`group:"actions"`)))
}
