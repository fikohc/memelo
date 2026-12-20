package service

import (
	"slices"
	"testing"

	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/ocr"
)

func score(name string, p float64) ocr.TagScore { return ocr.TagScore{Name: name, Probability: p} }

func TestSelectTags(t *testing.T) {
	strict := 0.9
	vocabulary := []entity.Tag{
		{Name: "cat"}, {Name: "dog"}, {Name: "wojak", Threshold: &strict}, {Name: "pepe"}, {Name: "anime"},
	}
	cases := []struct {
		name   string
		scores []ocr.TagScore
		max    int
		want   []string
	}{
		{"none", nil, 10, []string{}},
		{
			"threshold boundary is inclusive",
			[]ocr.TagScore{score("cat", 0.6), score("dog", 0.5999)},
			10, []string{"cat"},
		},
		{
			"per-tag threshold overrides the global one",
			[]ocr.TagScore{score("wojak", 0.8), score("pepe", 0.8)},
			10, []string{"pepe"},
		},
		{
			"per-tag threshold met",
			[]ocr.TagScore{score("wojak", 0.95)},
			10, []string{"wojak"},
		},
		{
			"unknown names are dropped",
			[]ocr.TagScore{score("giraffe", 0.99), score("cat", 0.7)},
			10, []string{"cat"},
		},
		{
			"names compare ignoring case and spaces, each once",
			[]ocr.TagScore{score(" CAT ", 0.7), score("cat", 0.8)},
			10, []string{"cat"},
		},
		{
			"most probable first, capped",
			[]ocr.TagScore{score("cat", 0.7), score("dog", 0.95), score("pepe", 0.8), score("anime", 0.65)},
			3, []string{"dog", "pepe", "cat"},
		},
		{
			"ties by name",
			[]ocr.TagScore{score("pepe", 0.7), score("cat", 0.7)},
			10, []string{"cat", "pepe"},
		},
	}
	for _, tc := range cases {
		got := selectTags(tc.scores, vocabulary, 0.6, tc.max)
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: selectTags() = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestTagHint(t *testing.T) {
	cases := []struct {
		name string
		in   *entity.Result
		want string
	}{
		{"no result", nil, ""},
		{"empty", &entity.Result{Caption: "  "}, ""},
		{"caption and text", &entity.Result{Caption: "sad cat", OnScreenText: "me on monday"},
			"Caption: sad cat\nText on the image: me on monday"},
		{"text only", &entity.Result{OnScreenText: "hi"}, "Text on the image: hi"},
	}
	for _, tc := range cases {
		if got := tagHint(tc.in); got != tc.want {
			t.Errorf("%s: tagHint() = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestTagThreshold(t *testing.T) {
	own := 0.8
	if got := tagThreshold(entity.Tag{Threshold: &own}, 0.6); got != 0.8 {
		t.Errorf("own threshold = %v", got)
	}
	if got := tagThreshold(entity.Tag{}, 0.6); got != 0.6 {
		t.Errorf("default threshold = %v", got)
	}
}
