package openrouter

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fikohc/memelo/storage-service/ocr/decision"
)

func TestOpenRouterChatTagger(t *testing.T) {
	var got map[string]any
	var path, auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth = r.URL.Path, r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&got)
		args, _ := json.Marshal(map[string]any{"answers": []any{
			map[string]any{"key": "q0000", "probability": 0.8},
			map[string]any{"key": "q0002", "probability": 0.1},
		}})
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "c1", "object": "chat.completion", "created": 1, "model": "m",
			"choices": []any{map[string]any{
				"index": 0, "finish_reason": "tool_calls",
				"message": map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{map[string]any{
					"id": "t1", "type": "function",
					"function": map[string]any{"name": decision.ChatToolName, "arguments": string(args)},
				}}},
			}},
		})
	}))
	defer srv.Close()

	tagger := NewOpenRouterChatTagger(testBase, srv.Client(), srv.URL, "or-key", "google/gemini-3-flash-preview", "Tag it.", "Report probabilities.")
	scores, err := tagger.TagImage(context.Background(), urlImage(), "image/jpeg", testCandidates, "Caption: cat")
	if err != nil {
		t.Fatalf("TagImage() error = %v", err)
	}
	if path != "/chat/completions" || auth != "Bearer or-key" || got["model"] != "google/gemini-3-flash-preview" {
		t.Errorf("request path %q auth %q model %v", path, auth, got["model"])
	}
	body, _ := json.Marshal(got)
	for _, want := range []string{decision.ChatToolName, testPresignedUrl, "q0001: is it a dog?", "Caption: cat", "Tag it.", "Report probabilities."} {
		if !strings.Contains(string(body), want) {
			t.Errorf("request lacks %q", want)
		}
	}
	if p := probs(scores); len(p) != 2 || p["cat"] != 0.8 || p["pepe"] != 0.1 {
		t.Errorf("scores = %v", scores)
	}
}

func TestOpenRouterChatTaggerNoToolCall(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"c1","object":"chat.completion","created":1,"model":"m","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"hi"}}]}`)
	}))
	defer srv.Close()
	tagger := NewOpenRouterChatTagger(testBase, srv.Client(), srv.URL, "k", "m", "Tag it.", "Report probabilities.")
	if _, err := tagger.TagImage(context.Background(), inlineImage(), "image/jpeg", testCandidates, ""); err == nil {
		t.Error("TagImage() without a tool call: error = nil")
	}
}
