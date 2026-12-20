package decision_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fikohc/memelo/common/temp"
	"github.com/fikohc/memelo/storage-service/ocr"
	"github.com/fikohc/memelo/storage-service/ocr/decision"
	"github.com/fikohc/memelo/storage-service/ocr/gapi"
	"github.com/fikohc/memelo/storage-service/ocr/openrouter"
)

// Live smoke tests against the real decision APIs, to compare providers and
// calibrate the threshold. They run only with an API key:
//
//	OPENROUTER_API_KEY=... GEMINI_API_KEY=... go test ./ocr/decision -run Live -v
//
// LIVE_TAG_IMAGE picks the image (default: samples/img_1.jpg of the repo).

var liveCandidates = []ocr.TagCandidate{
	{Name: "cat", Description: "a cat is shown"},
	{Name: "dog", Description: "a dog is shown"},
	{Name: "person", Description: "a real person is shown"},
	{Name: "cartoon", Description: "drawn, not a photo"},
	{Name: "text meme", Description: "the joke is mostly in text on the image"},
	{Name: "anime", Description: "anime or manga style"},
	{Name: "food", Description: "food is shown"},
	{Name: "politics", Description: "about politicians or politics"},
	{Name: "gaming", Description: "about video games"},
	{Name: "sad", Description: "the mood is sad or depressing"},
}

var liveTemplates = decision.Templates{
	Question:  `Does the tag "{name}" apply to this meme? The tag means: {description}`,
	TrueDesc:  `The meme clearly shows or is about "{name}".`,
	FalseDesc: `"{name}" is not in the meme or only loosely related to it.`,
}

func liveImage(t *testing.T) temp.Data {
	path := os.Getenv("LIVE_TAG_IMAGE")
	if path == "" {
		path = filepath.Join("..", "..", "..", "..", "samples", "img_1.jpg")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return temp.DataBytes(raw)
}

var liveBase = decision.NewBase(liveTemplates, 500)

func runLive(t *testing.T, tagger ocr.LlmTagger) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	scores, err := tagger.TagImage(ctx, liveImage(t), "image/jpeg", liveCandidates, "")
	if err != nil {
		t.Fatalf("TagImage() error = %v", err)
	}
	if len(scores) == 0 {
		t.Fatalf("no tag was answered")
	}
	for _, s := range scores {
		if s.Probability < 0 || s.Probability > 1 {
			t.Errorf("%s: probability %v out of [0, 1]", s.Name, s.Probability)
		}
		t.Logf("%-10s %.3f", s.Name, s.Probability)
	}
}

func TestLiveOpenRouter(t *testing.T) {
	key := os.Getenv("OPENROUTER_API_KEY")
	if key == "" {
		t.Skip("OPENROUTER_API_KEY is not set")
	}
	runLive(t, openrouter.NewOpenRouterDecisionTagger(liveBase, &http.Client{Timeout: time.Minute}, "", key, "", nil))
}

func TestLiveGemini(t *testing.T) {
	key := os.Getenv("GEMINI_API_KEY")
	if key == "" {
		t.Skip("GEMINI_API_KEY is not set")
	}
	runLive(t, gapi.NewGapiDecisionTagger(liveBase, &http.Client{Timeout: time.Minute}, "", key, "", "medium"))
}

// Chat mode: the same candidates through a chat model. The model is
// LIVE_OPENROUTER_CHAT_MODEL / LIVE_GEMINI_CHAT_MODEL, or the config.yaml
// extractor default.

// The chat prompts of config.yaml.
const (
	liveChatPrompt = "You tag memes for a meme search engine. For every question below give the probability (0 to 1) that the tag fits the meme. Most tags fit no meme, so most answers should be low. Call assign_tags once with an answer for every question key."
	liveChatTool   = "Report for every question key the probability (0 to 1) that the answer is yes."
)

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func TestLiveOpenRouterChat(t *testing.T) {
	key := os.Getenv("OPENROUTER_API_KEY")
	if key == "" {
		t.Skip("OPENROUTER_API_KEY is not set")
	}
	model := envOr("LIVE_OPENROUTER_CHAT_MODEL", "google/gemini-3-flash-preview")
	runLive(t, openrouter.NewOpenRouterChatTagger(liveBase, &http.Client{Timeout: time.Minute}, "", key, model, liveChatPrompt, liveChatTool))
}

func TestLiveGeminiChat(t *testing.T) {
	key := os.Getenv("GEMINI_API_KEY")
	if key == "" {
		t.Skip("GEMINI_API_KEY is not set")
	}
	tagger, err := gapi.NewGapiChatTagger(liveBase, &http.Client{Timeout: time.Minute}, "", key, envOr("LIVE_GEMINI_CHAT_MODEL", "gemini-helium"), liveChatPrompt, liveChatTool)
	if err != nil {
		t.Fatal(err)
	}
	runLive(t, tagger)
}
