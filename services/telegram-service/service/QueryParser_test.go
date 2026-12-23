package service

import (
	"slices"
	"testing"
)

func TestParseSearchQuery(t *testing.T) {
	cases := []struct {
		query, text, typ string
		tags             []string
	}{
		{"", "", "", nil},
		{"funny cat", "funny cat", "", nil},
		{"#cat", "", "", []string{"cat"}},
		{"#Cat #dog dancing", "dancing", "", []string{"cat", "dog"}},
		{"#cat #video dancing -tag:funny", "dancing", "video", []string{"cat", "funny"}},
		{"#IMAGE meme", "meme", "image", nil},
		{"dancing #cat", "dancing #cat", "", nil},
		{"  #cat   two  words ", "two words", "", []string{"cat"}},
		{"#", "", "", nil},
		{"# cat", "cat", "", nil},
		{"#cat #cat -tag:CAT", "", "", []string{"cat"}},
		{"a -tag:x b -tag:y", "a b", "", []string{"x", "y"}},
		{"-tag:image", "", "", []string{"image"}},
		{"cat -type:Video", "cat", "video", nil},
		{"#image cat -type:video", "cat", "video", nil},
		{"x-tag:y", "x-tag:y", "", nil},
	}
	for _, c := range cases {
		got := ParseSearchQuery(c.query)
		typ := ""
		if got.Type != nil {
			typ = *got.Type
		}
		if got.Text != c.text || typ != c.typ || !slices.Equal(got.Tags, c.tags) {
			t.Errorf("%q: got text %q type %q tags %v; want %q %q %v", c.query, got.Text, typ, got.Tags, c.text, c.typ, c.tags)
		}
	}
}
