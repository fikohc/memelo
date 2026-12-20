package entity

// ElasticSortKey maps sort field names to their last-result values.
// Used as a pagination cursor for Elasticsearch search_after.
type ElasticSortKey []string

// SearchFilter restricts meme searches. Type nil matches every media type;
// a meme matches Tags if it has all of them.
type SearchFilter struct {
	Type *MetadataType
	Tags []string
}
