package job

import (
	"context"
	"strings"
	"testing"

	"github.com/fikohc/memelo/telegram-service/entity"
	"github.com/google/uuid"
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

func (neither) Spec() StateSpec { return StateSpec{Status: entity.JobStatusNew, Sources: Sources} }

func allStates() []State {
	return []State{
		local{StateSpec{entity.JobStatusNew, Sources}},
		local{StateSpec{entity.JobStatusDownloading, []entity.JobSource{entity.JobSourceTelegramFile}}},
		remote{StateSpec{entity.JobStatusDownloading, []entity.JobSource{entity.JobSourceYoutube}}},
		remote{StateSpec{entity.JobStatusStoring, Sources}},
		local{StateSpec{entity.JobStatusReplying, Sources}},
	}
}

func TestNewRegistry_AllStatusesCovered(t *testing.T) {
	r, err := NewRegistry(RegistryParams{States: allStates()})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	for _, src := range Sources {
		for _, status := range flow[:len(flow)-1] {
			if _, err := r.lookup(&entity.Job{Source: src, Status: status}); err != nil {
				t.Errorf("lookup %s/%s: %v", src, status, err)
			}
		}
	}
	yt, _ := r.lookup(&entity.Job{Source: entity.JobSourceYoutube, Status: entity.JobStatusDownloading})
	if _, ok := yt.(RemoteState); !ok {
		t.Error("youtube DOWNLOADING must be the remote state")
	}
}

func TestNewRegistry_MissingState_Fails(t *testing.T) {
	states := allStates()[:4] // no REPLYING
	if _, err := NewRegistry(RegistryParams{States: states}); err == nil || !strings.Contains(err.Error(), "replying") {
		t.Fatalf("err = %v, want missing replying", err)
	}
}

func TestNewRegistry_TwoStatesForOneStatus_Fails(t *testing.T) {
	states := append(allStates(), local{StateSpec{entity.JobStatusStoring, []entity.JobSource{entity.JobSourceYoutube}}})
	if _, err := NewRegistry(RegistryParams{States: states}); err == nil || !strings.Contains(err.Error(), "two states") {
		t.Fatalf("err = %v, want two states", err)
	}
}

func TestNewRegistry_StateNeitherLocalNorRemote_Fails(t *testing.T) {
	if _, err := NewRegistry(RegistryParams{States: append(allStates(), neither{})}); err == nil {
		t.Fatal("want an error")
	}
}

func TestNext_FollowsFlow(t *testing.T) {
	want := map[entity.JobStatus]entity.JobStatus{
		entity.JobStatusNew:         entity.JobStatusDownloading,
		entity.JobStatusDownloading: entity.JobStatusStoring,
		entity.JobStatusStoring:     entity.JobStatusReplying,
		entity.JobStatusReplying:    entity.JobStatusDone,
	}
	for from, to := range want {
		if got, err := next(from); err != nil || got != to {
			t.Errorf("next(%s) = %s, %v; want %s", from, got, err, to)
		}
	}
	if _, err := next(entity.JobStatusDone); err == nil {
		t.Error("DONE has no next status")
	}
}

func TestRequestId_DeterministicPerAttempt(t *testing.T) {
	job := uuid.New()
	a := RequestId(job, entity.JobStatusStoring, 0)
	if a != RequestId(job, entity.JobStatusStoring, 0) {
		t.Error("a re-send must reuse the request id")
	}
	if a == RequestId(job, entity.JobStatusStoring, 1) || a == RequestId(job, entity.JobStatusDownloading, 0) || a == RequestId(uuid.New(), entity.JobStatusStoring, 0) {
		t.Error("another attempt, status or job must get another request id")
	}
}
