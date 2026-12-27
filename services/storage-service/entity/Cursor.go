package entity

import "github.com/google/uuid"

// Cursor is where a paged query goes on: an opaque string that only the
// query which returned it reads. Empty starts from the beginning; a cursor a
// query can't read starts over too.
type Cursor string

// ListFilter restricts a listing of memes. Zero fields match everything.
type ListFilter struct {
	Type      *MetadataType
	AccountId *uuid.UUID
	// Untagged keeps memes without tags.
	Untagged bool
}

// SearchFilter restricts meme searches. Type nil matches every media type;
// a meme matches Tags if it has all of them.
type SearchFilter struct {
	Type *MetadataType
	Tags []string
}
