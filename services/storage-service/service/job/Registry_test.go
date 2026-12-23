package job

import (
	"context"
	"strings"
	"testing"

	"github.com/fikohc/memelo/storage-service/entity"
)

type fakeLocal struct{ spec StateSpec }

func (f fakeLocal) Spec() StateSpec          { return f.spec }
func (f fakeLocal) Applies(*entity.Job) bool { return true }
func (f fakeLocal) Run(context.Context, *JobContext) (Outcome, error) {
	return Next(), nil
}

// allStates covers every flow with fake local states.
func allStates() []State {
	var states []State
	for typ, flow := range flows {
		for _, status := range flow {
			media := mediaTypes
			if typ == entity.JobTypeAction {
				media = nil // no media
			}
			states = append(states, fakeLocal{spec: StateSpec{Status: status, Types: []entity.JobType{typ}, Media: media}})
		}
	}
	return states
}

func TestNewRegistry_AllFlowsCovered(t *testing.T) {
	if _, err := NewRegistry(allStates()); err != nil {
		t.Fatalf("registry: %v", err)
	}
}

func TestNewRegistry_MissingState_Fails(t *testing.T) {
	_, err := NewRegistry(allStates()[1:])
	if err == nil || !strings.Contains(err.Error(), "no state for") {
		t.Fatalf("err = %v, want a missing state reported", err)
	}
}

func TestNewRegistry_TwoStatesForOneStatus_Fails(t *testing.T) {
	states := allStates()
	_, err := NewRegistry(append(states, states[0]))
	if err == nil || !strings.Contains(err.Error(), "has two states") {
		t.Fatalf("err = %v, want a duplicate state reported", err)
	}
}

func TestRegistry_LookupAndNext(t *testing.T) {
	r, err := NewRegistry(allStates())
	if err != nil {
		t.Fatalf("registry: %v", err)
	}
	video := &entity.Job{Type: entity.JobTypeCreateMeme, MediaType: entity.VideoMetadataType, Status: entity.JobStatusEncoding}
	if st := r.Lookup(video); st == nil || st.Spec().Status != entity.JobStatusEncoding {
		t.Fatalf("lookup = %v, want the encoding state", st)
	}
	if next := r.Next(video); next != entity.JobStatusProcessing {
		t.Fatalf("next = %s, want processing", next)
	}
	saving := &entity.Job{Type: entity.JobTypeRecomputeItem, MediaType: entity.ImageMetadataType, Status: entity.JobStatusSaving}
	if next := r.Next(saving); next != entity.JobStatusDone {
		t.Fatalf("next after saving = %s, want done", next)
	}
	dedup := &entity.Job{Type: entity.JobTypeRecomputeItem, MediaType: entity.VideoMetadataType, Status: entity.JobStatusDeduplicating}
	if next := r.Next(dedup); next != entity.JobStatusComparing {
		t.Fatalf("next after deduplicating = %s, want comparing", next)
	}
}

func TestRequestId_DeterministicPerAttempt(t *testing.T) {
	j := &entity.Job{Type: entity.JobTypeCreateMeme}
	a := requestId(j.Id, entity.JobStatusEncoding, "convert", 1)
	if a != requestId(j.Id, entity.JobStatusEncoding, "convert", 1) {
		t.Fatal("same request got two ids: a re-send would run twice at ffmpeg-service")
	}
	if a == requestId(j.Id, entity.JobStatusEncoding, "convert", 2) {
		t.Fatal("a retry reused the id of the failed attempt")
	}
}

func TestRegistry_ActionFlowHasNoMedia(t *testing.T) {
	r, err := NewRegistry(allStates())
	if err != nil {
		t.Fatalf("registry: %v", err)
	}
	j := &entity.Job{Type: entity.JobTypeAction, Status: entity.JobStatusSpawning}
	if st := r.Lookup(j); st == nil || st.Spec().Status != entity.JobStatusSpawning {
		t.Fatalf("lookup = %v, want the spawning state", st)
	}
	if next := r.Next(j); next != entity.JobStatusWaitingChildren {
		t.Fatalf("next = %s, want waiting_children", next)
	}
	j.Status = entity.JobStatusWaitingChildren
	if next := r.Next(j); next != entity.JobStatusDone {
		t.Fatalf("next = %s, want done", next)
	}
}
