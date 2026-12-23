package decision

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"testing"

	"github.com/fikohc/memelo/common/temp"
	"github.com/fikohc/memelo/storage-service/ocr"
)

// fakeDecide answers every question with its probability, except refused
// keys, and records the requests.
type fakeDecide struct {
	mu       sync.Mutex
	requests [][]Question
	prob     func(q Question) (float64, bool)
	err      error
}

func (f *fakeDecide) decide(_ context.Context, qs []Question) (map[string]Answer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, qs)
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
	qs := NewBase(testTemplates, 10).Questions([]ocr.TagCandidate{{Name: "cat", Description: "a cat"}, {Name: "dog"}})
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

func TestScore(t *testing.T) {
	f := &fakeDecide{prob: func(q Question) (float64, bool) {
		var i int
		_, _ = fmt.Sscanf(q.Key, "q%04d", &i)
		return float64(i%10) / 10, i%7 != 0 // every 7th is refused
	}}
	scores, err := NewBase(testTemplates, 500).Score(context.Background(), candidates(1200), f.decide)
	if err != nil {
		t.Fatalf("Score() error = %v", err)
	}

	sizes := []int{}
	for _, r := range f.requests {
		sizes = append(sizes, len(r))
	}
	sort.Ints(sizes)
	if fmt.Sprint(sizes) != "[200 500 500]" {
		t.Errorf("request sizes = %v, want [200 500 500]", sizes)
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

func TestScoreNoCandidates(t *testing.T) {
	f := &fakeDecide{}
	scores, err := NewBase(testTemplates, 10).Score(context.Background(), nil, f.decide)
	if err != nil || scores != nil || len(f.requests) != 0 {
		t.Errorf("Score() = %v, %v with %d requests, want no call", scores, err, len(f.requests))
	}
}

func TestScoreError(t *testing.T) {
	f := &fakeDecide{err: fmt.Errorf("blocked: %w", ocr.ErrNoTags)}
	if _, err := NewBase(testTemplates, 10).Score(context.Background(), candidates(3), f.decide); !errors.Is(err, ocr.ErrNoTags) {
		t.Errorf("Score() error = %v, want ErrNoTags", err)
	}
}

// s3Data is S3-backed data with a presigned URL, or without one (urlErr).
type s3Data struct {
	temp.Data
	url    string
	urlErr error
	gcs    bool
}

func (s s3Data) IsGsSupported() bool                             { return s.gcs }
func (s s3Data) GetS3Path(context.Context) (string, error)       { return "", nil }
func (s s3Data) GetS3Url(context.Context) (string, error)        { return "", nil }
func (s s3Data) GetPresignedUrl(context.Context) (string, error) { return s.url, s.urlErr }

func TestMediaOf(t *testing.T) {
	ctx, log := context.Background(), slog.Default()
	raw := []byte("jpeg bytes")
	b64 := base64.StdEncoding.EncodeToString(raw)
	const public = "https://storage.googleapis.com/b/img?sig=1"

	m, err := MediaOf(ctx, s3Data{Data: temp.DataBytes(raw), url: public}, "image/jpeg", PublicHTTPS, log)
	if err != nil || m.Url != public || m.Base64 != "" || m.DataURL() != public {
		t.Errorf("public S3 data: %+v, %v", m, err)
	}
	m, err = MediaOf(ctx, s3Data{Data: temp.DataBytes(raw), url: "http://localhost:9000/b/img?sig=1"}, "image/jpeg", PublicHTTPS, log)
	if err != nil || m.Url != "" || m.Base64 != b64 {
		t.Errorf("local S3 data: %+v, %v, want it inline", m, err)
	}
	m, err = MediaOf(ctx, s3Data{Data: temp.DataBytes(raw), url: public}, "image/jpeg", GcsOnly, log)
	if err != nil || m.Url != "" || m.Base64 != b64 {
		t.Errorf("non-GCS S3 data, GCS only: %+v, %v", m, err)
	}
	m, err = MediaOf(ctx, s3Data{Data: temp.DataBytes(raw), url: public, gcs: true}, "image/jpeg", GcsOnly, log)
	if err != nil || m.Url != public {
		t.Errorf("GCS data, GCS only: %+v, %v", m, err)
	}
	m, err = MediaOf(ctx, s3Data{Data: temp.DataBytes(raw), urlErr: errors.New("no url")}, "image/jpeg", PublicHTTPS, log)
	if err != nil || m.Url != "" || m.Base64 != b64 {
		t.Errorf("S3 data without url: %+v, %v", m, err)
	}
	m, err = MediaOf(ctx, temp.DataBytes(raw), "image/png", PublicHTTPS, log)
	if err != nil || m.Base64 != b64 || m.DataURL() != "data:image/png;base64,"+b64 {
		t.Errorf("bytes: %+v, %v", m, err)
	}
}

func TestNotPublicHTTPS(t *testing.T) {
	for raw, public := range map[string]bool{
		"https://storage.googleapis.com/b/o?X-Goog-Signature=1": true,
		"https://bucket.s3.eu-central-1.amazonaws.com/o":        true,
		"https://8.8.8.8/o":                        true,
		"https://[2001:4860::8888]/o":              true,
		"http://storage.googleapis.com/b/o":        false,
		"https://localhost:9000/b/o":               false,
		"https://minio:9000/b/o":                   false,
		"https://127.0.0.1/o":                      false,
		"https://10.0.0.5/o":                       false,
		"https://192.168.1.2/o":                    false,
		"https://172.18.0.3/o":                     false,
		"https://169.254.169.254/o":                false,
		"https://[::1]/o":                          false,
		"https://[fd00::1]/o":                      false,
		"https://minio.memelo.svc.cluster.local/o": false,
		"https://nas.local/o":                      false,
		"https://storage.internal/o":               false,
		"ftp://storage.googleapis.com/o":           false,
		"https:///o":                               false,
	} {
		if got := notPublicHTTPS(raw) == ""; got != public {
			t.Errorf("%s: public = %v, want %v (%q)", raw, got, public, notPublicHTTPS(raw))
		}
	}
}

func TestRetryable(t *testing.T) {
	for status, want := range map[int]bool{400: false, 404: false, 413: false, 422: false, 401: true, 402: true, 403: true, 429: true, 500: true, 502: true, 503: true} {
		if got := Retryable(status); got != want {
			t.Errorf("Retryable(%d) = %v, want %v", status, got, want)
		}
	}
}
