package entity

import "github.com/google/uuid"

type MetadataType string

const ImageMetadataType MetadataType = "image"
const VideoMetadataType MetadataType = "video"

// MemeMetadata is a meme as the metadata storage keeps it: the row of the
// meme table with its embeddings.
type MemeMetadata struct {
	ImageId   uuid.UUID `validator:"required"`
	S3Id      uuid.UUID `validator:"required"`
	AccountId uuid.UUID `validator:"required"`
	Hash      string
	Result    string
	ThumbSize *Sizes `validator:"required"`
	ImageSize *Sizes
	Created   int64 `validator:"required"`
	Updated   int64

	EmbeddingList []EmbeddingItem

	Type MetadataType `validator:"required"`

	ResultData *Result

	ResultPerVideoSlices []ResultPerVideoSlice

	// Tags are names of the tag vocabulary (lowercase).
	Tags []string

	// Edited: the text or the thumbnail was edited by hand.
	Edited bool
	// TagsEdited: the tags were edited by hand; automatic tagging keeps them
	// unless a recompute includes manually edited memes.
	TagsEdited bool

	// Version is the row's version as GetById read it, for SaveIfUnchanged.
	Version *int64 `json:"-"`
}
