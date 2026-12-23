package action

import (
	"fmt"
	"slices"

	"go.uber.org/fx"
)

// Registry holds the registered actions by name.
type Registry struct {
	actions map[string]Action
}

type registryParams struct {
	fx.In

	Actions []Action `group:"actions"`
}

func newRegistryFx(p registryParams) (*Registry, error) { return NewRegistry(p.Actions) }

// NewRegistry indexes actions by name; two actions of one name fail.
func NewRegistry(actions []Action) (*Registry, error) {
	r := &Registry{actions: map[string]Action{}}
	for _, a := range actions {
		name := a.Name()
		if name == "" {
			return nil, fmt.Errorf("action registry: action %T has no name", a)
		}
		if prev, ok := r.actions[name]; ok {
			return nil, fmt.Errorf("action registry: %q is both %T and %T", name, prev, a)
		}
		r.actions[name] = a
	}
	return r, nil
}

// Get returns the action of name, nil if there is none.
func (r *Registry) Get(name string) Action { return r.actions[name] }

// Names lists the registered actions, sorted.
func (r *Registry) Names() []string {
	names := make([]string, 0, len(r.actions))
	for n := range r.actions {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}
