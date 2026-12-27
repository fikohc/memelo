package util

import (
	"testing"

	"github.com/fikohc/memelo/telegram-service/entity"
	"github.com/google/go-cmp/cmp"
)

func TestSerializeOffset(t *testing.T) {
	tests := []struct {
		name string
		p    *entity.PaginationOffset
		want string
	}{
		{"hybrid", &entity.PaginationOffset{Searcher: "hybrid", Cursor: "40"}, "hybrid:40"},
		{"all", &entity.PaginationOffset{Searcher: "all", Cursor: "1797720996151481:27905230-1412-42da-b970-8fa24fd7be50"},
			"all:1797720996151481:27905230-1412-42da-b970-8fa24fd7be50"},
		{"no cursor", &entity.PaginationOffset{Searcher: "hybrid"}, "hybrid:"},
		{"no searcher", &entity.PaginationOffset{Cursor: "40"}, ""},
		{"nil", nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := SerializeOffset(tt.p); got != tt.want {
				t.Errorf("SerializeOffset() = %q, want %q", got, tt.want)
			}
		})
	}
}

// Real cursors of storage-service round-trip and fit Telegram's 64 bytes.
func TestSerializeParse_RoundTrip(t *testing.T) {
	for _, p := range []*entity.PaginationOffset{
		{Searcher: "hybrid", Cursor: "40"},
		{Searcher: "hybrid", Cursor: "1000"},
		{Searcher: "all", Cursor: "1797720996151481:27905230-1412-42da-b970-8fa24fd7be50"},
		{Searcher: "all", Cursor: ""},
	} {
		offset := SerializeOffset(p)
		if got := ParseOffset(offset); !cmp.Equal(got, p) {
			t.Errorf("ParseOffset(SerializeOffset(%+v)) = %+v", p, got)
		}
		if len(offset) > MaxOffsetLength {
			t.Errorf("offset %q is %d bytes, Telegram takes at most %d", offset, len(offset), MaxOffsetLength)
		}
	}
}

// An offset of no known format starts the search over.
func TestParseOffset_Unknown(t *testing.T) {
	for _, offset := range []string{
		"",
		":40",
		// the earlier base64 binary format
		"DwBoeWJyaWRfc2VhcmNoZXICBMDAAAAAAAAAAMB8KzVytE4IkwSnxYB/AeA=",
	} {
		if got := ParseOffset(offset); got != nil {
			t.Errorf("ParseOffset(%q) = %+v, want nil", offset, got)
		}
	}
}
