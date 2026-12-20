package openrouter

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/fikohc/memelo/storage-service/ocr"
)

func TestOpenRouterDecisionTagger(t *testing.T) {
	var got map[string]any
	var auth, path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, path = r.Header.Get("Authorization"), r.URL.Path
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &got)
		_, _ = io.WriteString(w, `{"id":"d1","answers":{
			"q0000":{"type":"noul","noul":0.93,"confidence":0.93},
			"q0001":{"type":"refusal"}},
			"usage":{"input_tokens":120,"output_tokens":0,"cost":0.000012}}`)
	}))
	defer srv.Close()

	tagger := NewOpenRouterDecisionTagger(testBase, srv.Client(), srv.URL+"/api/v1/", "or-key", "", []string{"google-ai-studio"})
	scores, err := tagger.TagImage(context.Background(), inlineImage(), "image/jpeg", testCandidates, "Caption: cat")
	if err != nil {
		t.Fatalf("TagImage() error = %v", err)
	}

	if path != "/api/v1/decisions" || auth != "Bearer or-key" {
		t.Errorf("request path %q auth %q", path, auth)
	}
	if got["model"] != DefaultDecisionModel {
		t.Errorf("model = %v", got["model"])
	}
	state := got["state"].([]any)
	img := state[0].(map[string]any)
	if img["type"] != "image_url" || img["image_url"].(map[string]any)["url"] != "data:image/jpeg;base64,QUJD" {
		t.Errorf("image part = %v", img)
	}
	if len(state) != 2 || state[1] != "Caption: cat" {
		t.Errorf("hint part = %v", state)
	}
	q := got["questions"].(map[string]any)["q0001"].(map[string]any)
	crit := q["criteria"].(map[string]any)
	if q["type"] != "noul" || q["instructions"] != "is it a dog?" || crit["true"] != "a dog" || crit["false"] != "no dog" {
		t.Errorf("question = %v", q)
	}
	if order := got["provider"].(map[string]any)["order"].([]any); len(order) != 1 || order[0] != "google-ai-studio" {
		t.Errorf("provider = %v", got["provider"])
	}

	// The refusal and the missing answer are not answered.
	if p := probs(scores); len(p) != 1 || p["cat"] != 0.93 {
		t.Errorf("scores = %v", scores)
	}
}

func TestOpenRouterDecisionTaggerByUrl(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = io.WriteString(w, `{"answers":{}}`)
	}))
	defer srv.Close()

	tagger := NewOpenRouterDecisionTagger(testBase, srv.Client(), srv.URL, "k", "my/model", nil)
	if _, err := tagger.TagImage(context.Background(), urlImage(), "image/jpeg", testCandidates, ""); err != nil {
		t.Fatalf("TagImage() error = %v", err)
	}
	state := got["state"].([]any)
	if url := state[0].(map[string]any)["image_url"].(map[string]any)["url"]; url != testPresignedUrl {
		t.Errorf("image url = %v", url)
	}
	// No hint, no provider routing.
	if len(state) != 1 || got["provider"] != nil || got["model"] != "my/model" {
		t.Errorf("request = %v", got)
	}
}

func TestOpenRouterDecisionTaggerErrors(t *testing.T) {
	for status, noTags := range map[int]bool{400: true, 404: true, 401: false, 402: false, 403: false, 429: false, 502: false} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"error":{"code":1,"message":"nope"}}`)
		}))
		tagger := NewOpenRouterDecisionTagger(testBase, srv.Client(), srv.URL, "k", "", nil)
		_, err := tagger.TagImage(context.Background(), inlineImage(), "image/jpeg", testCandidates, "")
		srv.Close()
		if err == nil {
			t.Errorf("%d: TagImage() error = nil", status)
			continue
		}
		if errors.Is(err, ocr.ErrNoTags) != noTags {
			t.Errorf("%d: TagImage() error = %v, want ErrNoTags %v", status, err, noTags)
		}
	}
}
