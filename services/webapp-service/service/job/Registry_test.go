package job

import (
	"context"
	"strings"
	"testing"

	"github.com/fikohc/memelo/webapp/entity"
)

type local struct{ spec StateSpec }

func (s local) Spec() StateSpec { return s.spec }
func (s local) Run(context.Context, *entity.Job) (Outcome, error) {
	return Next(), nil
}

type remote struct{ spec StateSpec }

func (s remote) Spec() StateSpec          { return s.spec }
func (s remote) Kind() entity.RequestKind { return entity.RequestKindStorage }
func (s remote) OnResponse(context.Context, *entity.Job, *entity.JobResponse) (Outcome, error) {
	return Next(), nil
}

type neither struct{}

func (neither) Spec() StateSpec { return StateSpec{Status: entity.JobStatusNew} }

func TestNewRegistry_AllStatusesCovered(t *testing.T) {
	r, err := NewRegistry(RegistryParams{States: []State{
		local{StateSpec{entity.JobStatusNew}},
		remote{StateSpec{entity.JobStatusStoring}},
	}})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	for _, typ := range []entity.JobType{entity.JobTypeCreateMeme, entity.JobTypeUpdateMedia} {
		s, err := r.lookup(&entity.Job{Type: typ, Status: entity.JobStatusStoring})
		if _, ok := s.(RemoteState); err != nil || !ok {
			t.Errorf("%s/storing: %T, %v; want the remote state", typ, s, err)
		}
	}
}

func TestNewRegistry_Rejects(t *testing.T) {
	cases := map[string]struct {
		states []State
		want   string
	}{
		"missing status": {[]State{local{StateSpec{entity.JobStatusNew}}}, "no state for storing"},
		"two states": {[]State{
			local{StateSpec{entity.JobStatusNew}}, local{StateSpec{entity.JobStatusNew}}, remote{StateSpec{entity.JobStatusStoring}},
		}, "two states for new"},
		"neither local nor remote": {[]State{neither{}, remote{StateSpec{entity.JobStatusStoring}}}, "neither local nor remote"},
	}
	for name, c := range cases {
		if _, err := NewRegistry(RegistryParams{States: c.states}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
	}
}

func TestNext_FollowsTheFlow(t *testing.T) {
	if s, err := next(entity.JobStatusNew); err != nil || s != entity.JobStatusStoring {
		t.Errorf("next(new) = %s, %v", s, err)
	}
	if s, err := next(entity.JobStatusStoring); err != nil || s != entity.JobStatusDone {
		t.Errorf("next(storing) = %s, %v", s, err)
	}
	if _, err := next(entity.JobStatusDone); err == nil {
		t.Error("next(done) must fail")
	}
}
