package gapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/fikohc/memelo/storage-service/ocr"
)

func TestGapiDecisionTagger(t *testing.T) {
	var got map[string]any
	var key, path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key, path = r.Header.Get("x-goog-api-key"), r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = io.WriteString(w, `{"answers":{
			"q0000":{"type":"noul","noul":0.12,"confidence":0.88},
			"q0001":{"type":"noul","noul":0.97,"confidence":0.97}},
			"usage":{"total_input_tokens":300,"total_output_tokens":0,"total_tokens":300}}`)
	}))
	defer srv.Close()

	tagger := NewGapiDecisionTagger(testBase, srv.Client(), srv.URL, "g-key", "models/gemini-decision-2", "medium")
	scores, err := tagger.TagImage(context.Background(), inlineImage(), "image/jpeg", testCandidates, "Caption: dog")
	if err != nil {
		t.Fatalf("TagImage() error = %v", err)
	}
	if path != "/v1beta/decisions" || key != "g-key" {
		t.Errorf("request path %q key %q", path, key)
	}
	// The model id is bare: a models/ prefix is rejected by the API.
	if got["model"] != "gemini-decision-2" {
		t.Errorf("model = %v", got["model"])
	}
	input := got["input"].([]any)
	img := input[0].(map[string]any)
	if img["type"] != "image" || img["data"] != "QUJD" || img["uri"] != nil || img["mime_type"] != "image/jpeg" || img["resolution"] != "medium" {
		t.Errorf("image block = %v", img)
	}
	if txt := input[1].(map[string]any); txt["type"] != "text" || txt["text"] != "\nCaption: dog" {
		t.Errorf("hint block = %v", txt)
	}
	q := got["questions"].(map[string]any)["q0000"].(map[string]any)
	crit := q["criteria"].(map[string]any)
	if q["type"] != "noul" || q["instructions"] != "is it a cat?" || crit["true_description"] != "a cat" || crit["false_description"] != "no cat" {
		t.Errorf("question = %v", q)
	}
	// pepe has no answer.
	if p := probs(scores); len(p) != 2 || p["cat"] != 0.12 || p["dog"] != 0.97 {
		t.Errorf("scores = %v", scores)
	}
}

func TestGapiDecisionTaggerByUrl(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = io.WriteString(w, `{"answers":{}}`)
	}))
	defer srv.Close()

	tagger := NewGapiDecisionTagger(testBase, srv.Client(), srv.URL, "k", "", "")
	if _, err := tagger.TagImage(context.Background(), urlImage(), "image/jpeg", testCandidates, ""); err != nil {
		t.Fatalf("TagImage() error = %v", err)
	}
	img := got["input"].([]any)[0].(map[string]any)
	if img["uri"] != testPresignedUrl || img["data"] != nil || img["mime_type"] != "image/jpeg" {
		t.Errorf("image block = %v", img)
	}
}

func TestGapiDecisionTaggerBlocked(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"prompt_feedback":{"block_reason":"image_safety","block_reason_message":"blocked"}}`)
	}))
	defer srv.Close()
	tagger := NewGapiDecisionTagger(testBase, srv.Client(), srv.URL, "k", "", "")
	if _, err := tagger.TagImage(context.Background(), inlineImage(), "image/jpeg", testCandidates, ""); !errors.Is(err, ocr.ErrNoTags) {
		t.Errorf("TagImage() error = %v, want ErrNoTags", err)
	}
}

func TestGapiDecisionTaggerErrorObject(t *testing.T) {
	for code, noTags := range map[int]bool{400: true, 429: false} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"error":{"code":`+jsonInt(code)+`,"message":"x"}}`)
		}))
		tagger := NewGapiDecisionTagger(testBase, srv.Client(), srv.URL, "k", "", "")
		_, err := tagger.TagImage(context.Background(), inlineImage(), "image/jpeg", testCandidates, "")
		srv.Close()
		if err == nil || errors.Is(err, ocr.ErrNoTags) != noTags {
			t.Errorf("error object %d: TagImage() error = %v, want ErrNoTags %v", code, err, noTags)
		}
	}
}

func TestGapiDecisionTaggerStatus(t *testing.T) {
	for status, noTags := range map[int]bool{400: true, 404: true, 403: false, 429: false, 503: false} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
		}))
		tagger := NewGapiDecisionTagger(testBase, srv.Client(), srv.URL, "k", "", "")
		_, err := tagger.TagImage(context.Background(), inlineImage(), "image/jpeg", testCandidates, "")
		srv.Close()
		if err == nil || errors.Is(err, ocr.ErrNoTags) != noTags {
			t.Errorf("%d: TagImage() error = %v, want ErrNoTags %v", status, err, noTags)
		}
	}
}

func jsonInt(i int) string {
	b, _ := json.Marshal(i)
	return string(b)
}

func TestGapiDecisionTaggerNonGcsS3SentInline(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = io.WriteString(w, `{"answers":{}}`)
	}))
	defer srv.Close()

	tagger := NewGapiDecisionTagger(testBase, srv.Client(), srv.URL, "k", "", "")
	if _, err := tagger.TagImage(context.Background(), minioImage(), "image/jpeg", testCandidates, ""); err != nil {
		t.Fatalf("TagImage() error = %v", err)
	}
	img := got["input"].([]any)[0].(map[string]any)
	if img["uri"] != nil || img["data"] != "QUJD" {
		t.Errorf("image block = %v, want the bytes inline: Gemini can't fetch a non-GCS URL", img)
	}
}

func TestGcsUrl(t *testing.T) {
	ctx, log := context.Background(), slog.Default()
	if url, ok := gcsUrl(ctx, urlImage(), "inline", log); !ok || url != testPresignedUrl {
		t.Errorf("GCS data: %q, %v, want its presigned url", url, ok)
	}
	if _, ok := gcsUrl(ctx, minioImage(), "inline", log); ok {
		t.Error("non-GCS S3 data got a url")
	}
	if _, ok := gcsUrl(ctx, inlineImage(), "inline", log); ok {
		t.Error("in-memory data got a url")
	}
}
