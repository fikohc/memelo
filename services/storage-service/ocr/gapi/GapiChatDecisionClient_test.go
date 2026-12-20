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

func TestGeminiChatDecide(t *testing.T) {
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

	c, err := NewGeminiChatDecisionClient(srv.Client(), srv.URL, "g-key", "gemini-helium", "Tag it.")
	if err != nil {
		t.Fatal(err)
	}
	answers, err := c.Decide(context.Background(), testImage, "Caption: dog", testQuestions)
	if err != nil {
		t.Fatalf("Decide() error = %v", err)
	}
	if !strings.HasSuffix(path, "/models/gemini-helium:generateContent") || key != "g-key" {
		t.Errorf("request path %q key %q", path, key)
	}
	for _, want := range []string{"Tag it.", "q0000: is it a cat?", "Caption: dog", `"mimeType":"image/jpeg"`, `"data":"QUJD"`, decision.ChatToolName} {
		if !strings.Contains(body, want) {
			t.Errorf("request lacks %q", want)
		}
	}
	if len(answers) != 1 || answers["q0001"].Probability != 0.7 {
		t.Errorf("answers = %v", answers)
	}
}

func TestGeminiChatDecideBlocked(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"promptFeedback":{"blockReason":"SAFETY"}}`)
	}))
	defer srv.Close()
	c, err := NewGeminiChatDecisionClient(srv.Client(), srv.URL, "k", "m", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Decide(context.Background(), testImage, "", testQuestions); !errors.Is(err, ocr.ErrNoTags) {
		t.Errorf("Decide() error = %v, want ErrNoTags", err)
	}
}
