package entity

import "github.com/google/uuid"

type MetadataType string

const ImageMetadataType MetadataType = "image"
const VideoMetadataType MetadataType = "video"

type ElasticImageMetaData struct {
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

	Edited bool

	// SeqNo and PrimaryTerm are the document's version as GetById read it,
	// for SaveIfUnchanged; not stored.
	SeqNo       *int64 `json:"-"`
	PrimaryTerm *int64 `json:"-"`
}
