package job

import (
	"fmt"
	"slices"

	"github.com/fikohc/memelo/storage-service/entity"
)

// mediaFlow is the status order of create_meme and recompute_item jobs.
var mediaFlow = []entity.JobStatus{
	entity.JobStatusNew,
	entity.JobStatusHashing,
	entity.JobStatusEncoding,
	entity.JobStatusProcessing,
	entity.JobStatusFraming,
	entity.JobStatusEmbedding,
	entity.JobStatusDeduplicating,
	entity.JobStatusComparing,
	entity.JobStatusExtracting,
	entity.JobStatusTagging,
	entity.JobStatusAudioExtracting,
	entity.JobStatusRecognizingMusic,
	entity.JobStatusSaving,
}

// flows is the status order per job type; after the last status the job is DONE.
var flows = map[entity.JobType][]entity.JobStatus{
	entity.JobTypeCreateMeme:    mediaFlow,
	entity.JobTypeRecomputeItem: mediaFlow,
	entity.JobTypeUpdateMedia: {
		entity.JobStatusNew,
		entity.JobStatusEncoding,
		entity.JobStatusFraming,
		entity.JobStatusProcessing,
		entity.JobStatusSaving,
	},
	entity.JobTypeAction: {
		entity.JobStatusNew,
		entity.JobStatusSpawning,
		entity.JobStatusWaitingChildren,
	},
}

var mediaTypes = []entity.MetadataType{entity.ImageMetadataType, entity.VideoMetadataType}

// flowMedia are the media types a job type's states are registered for:
// none ("") for action jobs.
func flowMedia(typ entity.JobType) []entity.MetadataType {
	if typ == entity.JobTypeAction {
		return []entity.MetadataType{""}
	}
	return mediaTypes
}

type stateKey struct {
	typ    entity.JobType
	media  entity.MetadataType
	status entity.JobStatus
}

// Registry maps every (job type, media type, status) of the flows to its state.
type Registry struct {
	states map[stateKey]State
}

// NewRegistry indexes states and checks that every status of every flow has
// exactly one state.
func NewRegistry(states []State) (*Registry, error) {
	r := &Registry{states: map[stateKey]State{}}
	for _, st := range states {
		spec := st.Spec()
		switch st.(type) {
		case LocalState, RemoteState:
		default:
			return nil, fmt.Errorf("job registry: state %T for %s is neither local nor remote", st, spec.Status)
		}
		media := spec.Media
		if len(media) == 0 {
			media = []entity.MetadataType{""}
		}
		for _, typ := range spec.Types {
			for _, m := range media {
				key := stateKey{typ: typ, media: m, status: spec.Status}
				if prev, ok := r.states[key]; ok {
					return nil, fmt.Errorf("job registry: %s/%s/%s has two states: %T and %T", typ, m, spec.Status, prev, st)
				}
				r.states[key] = st
			}
		}
	}

	for typ, flow := range flows {
		for _, m := range flowMedia(typ) {
			for _, status := range flow {
				if _, ok := r.states[stateKey{typ: typ, media: m, status: status}]; !ok {
					return nil, fmt.Errorf("job registry: no state for %s/%s/%s", typ, m, status)
				}
			}
		}
	}
	return r, nil
}

// Lookup returns the state of the job's current status, nil if there is none.
func (r *Registry) Lookup(job *entity.Job) State {
	return r.states[stateKey{typ: job.Type, media: job.MediaType, status: job.Status}]
}

// Next is the status after the job's current one: DONE after the last.
func (r *Registry) Next(job *entity.Job) entity.JobStatus {
	flow := flows[job.Type]
	i := slices.Index(flow, job.Status)
	if i < 0 || i == len(flow)-1 {
		return entity.JobStatusDone
	}
	return flow[i+1]
}
