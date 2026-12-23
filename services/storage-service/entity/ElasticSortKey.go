package entity

import "github.com/google/uuid"

// ElasticSortKey maps sort field names to their last-result values.
// Used as a pagination cursor for Elasticsearch search_after.
type ElasticSortKey []string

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
