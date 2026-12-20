package gapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fikohc/memelo/storage-service/ocr"
	"github.com/fikohc/memelo/storage-service/ocr/decision"
)

func TestGapiChatTagger(t *testing.T) {
	var body, path, key string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body, path, key = string(b), r.URL.Path, r.Header.Get("x-goog-api-key")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"candidates": []any{map[string]any{
			"content": map[string]any{"role": "model", "parts": []any{map[string]any{
				"functionCall": map[string]any{"name": decision.ChatToolName, "args": map[string]any{
					"answers": []any{map[string]any{"key": "q0001", "probability": 0.7}},
				}},
			}}},
		}}})
	}))
	defer srv.Close()

	tagger, err := NewGapiChatTagger(testBase, srv.Client(), srv.URL, "g-key", "gemini-helium", "Tag it.", "Report probabilities.")
	if err != nil {
		t.Fatal(err)
	}
	scores, err := tagger.TagImage(context.Background(), urlImage(), "image/jpeg", testCandidates, "Caption: dog")
	if err != nil {
		t.Fatalf("TagImage() error = %v", err)
	}
	if !strings.HasSuffix(path, "/models/gemini-helium:generateContent") || key != "g-key" {
		t.Errorf("request path %q key %q", path, key)
	}
	// The image goes by its presigned URL, not inline.
	for _, want := range []string{"Tag it.", "q0000: is it a cat?", "Caption: dog", `"fileUri":"` + testPresignedUrl, `"mimeType":"image/jpeg"`, decision.ChatToolName, "Report probabilities."} {
		if !strings.Contains(body, want) {
			t.Errorf("request lacks %q", want)
		}
	}
	if strings.Contains(body, "inlineData") {
		t.Errorf("request has inline data")
	}
	if p := probs(scores); len(p) != 1 || p["dog"] != 0.7 {
		t.Errorf("scores = %v", scores)
	}
}

func TestGapiChatTaggerBlocked(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"promptFeedback":{"blockReason":"SAFETY"}}`)
	}))
	defer srv.Close()
	tagger, err := NewGapiChatTagger(testBase, srv.Client(), srv.URL, "k", "m", "Tag it.", "Report probabilities.")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tagger.TagImage(context.Background(), urlImage(), "image/jpeg", testCandidates, ""); !errors.Is(err, ocr.ErrNoTags) {
		t.Errorf("TagImage() error = %v, want ErrNoTags", err)
	}
}
