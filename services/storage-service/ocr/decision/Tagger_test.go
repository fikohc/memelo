package decision

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"sort"
	"sync"
	"testing"

	"github.com/fikohc/memelo/common/temp"
	"github.com/fikohc/memelo/storage-service/ocr"
)

// fakeClient answers every question with its probability, except refused
// keys, and records the requests.
type fakeClient struct {
	mu       sync.Mutex
	requests [][]Question
	images   []Image
	hints    []string
	prob     func(q Question) (float64, bool)
	err      error
}

func (f *fakeClient) Decide(_ context.Context, image Image, hint string, qs []Question) (map[string]Answer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, qs)
	f.images = append(f.images, image)
	f.hints = append(f.hints, hint)
	if f.err != nil {
		return nil, f.err
	}
	answers := map[string]Answer{}
	for _, q := range qs {
		if p, ok := f.prob(q); ok {
			answers[q.Key] = Answer{Probability: p}
		}
	}
	return answers, nil
}

var testTemplates = Templates{
	Question:  "Q {name}: {description}",
	TrueDesc:  "T {name}",
	FalseDesc: "F {name}",
}

func candidates(n int) []ocr.TagCandidate {
	cs := make([]ocr.TagCandidate, n)
	for i := range cs {
		cs[i] = ocr.TagCandidate{Name: fmt.Sprintf("tag%d", i), Description: fmt.Sprintf("desc %d", i)}
	}
	return cs
}

func TestQuestions(t *testing.T) {
	tagger := NewTagger(&fakeClient{}, testTemplates, 10)
	qs := tagger.Questions([]ocr.TagCandidate{{Name: "cat", Description: "a cat"}, {Name: "dog"}})
	want := []Question{
		{Key: "q0000", Instructions: "Q cat: a cat", TrueDesc: "T cat", FalseDesc: "F cat"},
		// A tag without a description is described by its name.
		{Key: "q0001", Instructions: "Q dog: dog", TrueDesc: "T dog", FalseDesc: "F dog"},
	}
	for i := range want {
		if qs[i] != want[i] {
			t.Errorf("question %d = %+v, want %+v", i, qs[i], want[i])
		}
	}
}

func TestTagImage(t *testing.T) {
	client := &fakeClient{prob: func(q Question) (float64, bool) {
		var i int
		_, _ = fmt.Sscanf(q.Key, "q%04d", &i)
		return float64(i%10) / 10, i%7 != 0 // every 7th is refused
	}}
	tagger := NewTagger(client, testTemplates, 500)

	image := []byte("jpeg bytes")
	scores, err := tagger.TagImage(context.Background(), temp.DataBytes(image), "image/jpeg", candidates(1200), "hint")
	if err != nil {
		t.Fatalf("TagImage() error = %v", err)
	}

	sizes := []int{}
	for _, r := range client.requests {
		sizes = append(sizes, len(r))
	}
	sort.Ints(sizes)
	if fmt.Sprint(sizes) != "[200 500 500]" {
		t.Errorf("request sizes = %v, want [200 500 500]", sizes)
	}
	for i, img := range client.images {
		if img.MimeType != "image/jpeg" || img.Base64 != base64.StdEncoding.EncodeToString(image) || client.hints[i] != "hint" {
			t.Errorf("request %d image/hint = %+v %q", i, img, client.hints[i])
		}
	}

	wantAnswered := 1200 - (1200+6)/7
	if len(scores) != wantAnswered {
		t.Fatalf("scores = %d, want %d (refused ones dropped)", len(scores), wantAnswered)
	}
	for _, s := range scores {
		var i int
		_, _ = fmt.Sscanf(s.Name, "tag%d", &i)
		if i%7 == 0 || s.Probability != float64(i%10)/10 {
			t.Errorf("score %+v does not match its candidate", s)
		}
	}
}

func TestTagImageNoCandidates(t *testing.T) {
	client := &fakeClient{}
	scores, err := NewTagger(client, testTemplates, 10).TagImage(context.Background(), temp.DataBytes(nil), "image/jpeg", nil, "")
	if err != nil || scores != nil || len(client.requests) != 0 {
		t.Errorf("TagImage() = %v, %v with %d requests, want no call", scores, err, len(client.requests))
	}
}

func TestTagImageError(t *testing.T) {
	client := &fakeClient{err: fmt.Errorf("blocked: %w", ocr.ErrNoTags)}
	_, err := NewTagger(client, testTemplates, 10).TagImage(context.Background(), temp.DataBytes([]byte("x")), "image/jpeg", candidates(3), "")
	if !errors.Is(err, ocr.ErrNoTags) {
		t.Errorf("TagImage() error = %v, want ErrNoTags", err)
	}
}

func TestRetryable(t *testing.T) {
	for status, want := range map[int]bool{400: false, 404: false, 413: false, 422: false, 401: true, 402: true, 403: true, 429: true, 500: true, 502: true, 503: true} {
		if got := Retryable(status); got != want {
			t.Errorf("Retryable(%d) = %v, want %v", status, got, want)
		}
	}
}
