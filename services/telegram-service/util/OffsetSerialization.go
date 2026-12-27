package util

import (
	"strings"

	"github.com/fikohc/memelo/telegram-service/entity"
)

// MaxOffsetLength is the longest next_offset Telegram accepts, in bytes;
// a longer one fails the whole inline answer (NEXT_OFFSET_INVALID).
const MaxOffsetLength = 64

// offsetSeparator ends the searcher's name in an offset. Names have none;
// the cursor after it may (e.g. "<created>:<id>").
const offsetSeparator = ":"

// SerializeOffset is the inline answer's next_offset for a page:
// "<searcher>:<cursor>", e.g. "hybrid:40" or "all:1797720996151481:<id>".
// Both parts come from storage-service; the cursor is opaque here.
func SerializeOffset(p *entity.PaginationOffset) string {
	if p == nil || p.Searcher == "" {
		return ""
	}
	return p.Searcher + offsetSeparator + p.Cursor
}

// ParseOffset reads an offset SerializeOffset wrote. Anything else (empty,
// or an offset of an earlier format) is nil: the search starts over.
func ParseOffset(offset string) *entity.PaginationOffset {
	searcher, cursor, ok := strings.Cut(offset, offsetSeparator)
	if !ok || searcher == "" {
		return nil
	}
	return &entity.PaginationOffset{Searcher: searcher, Cursor: cursor}
}
