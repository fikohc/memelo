package decision

import (
	"strings"
	"testing"
)

func TestChatPrompt(t *testing.T) {
	qs := []Question{{Key: "q0000", Instructions: "is it a cat?", TrueDesc: "a cat", FalseDesc: "no cat"}}
	got := ChatPrompt("Tag it.", "Caption: cat", qs)
	want := "Tag it.\n\nKnown about the image:\nCaption: cat\n\nQuestions:\n- q0000: is it a cat? (yes: a cat; no: no cat)\n"
	if got != want {
		t.Errorf("ChatPrompt() = %q, want %q", got, want)
	}
	if strings.Contains(ChatPrompt("Tag it.", "", qs), "Known about") {
		t.Errorf("ChatPrompt() without hint mentions it")
	}
}

func TestChatAnswers(t *testing.T) {
	qs := []Question{{Key: "q0000"}, {Key: "q0001"}, {Key: "q0002"}}
	args := map[string]any{ChatAnswersProp: []any{
		map[string]any{"key": "q0000", "probability": 0.9},
		map[string]any{"key": "q0001", "probability": 1.4}, // clamped
		map[string]any{"key": "q9999", "probability": 0.9}, // not asked
		map[string]any{"key": "q0002"},                     // no probability
		"garbage",
	}}
	got := ChatAnswers(args, qs)
	if len(got) != 2 || got["q0000"].Probability != 0.9 || got["q0001"].Probability != 1 {
		t.Errorf("ChatAnswers() = %v", got)
	}
	if len(ChatAnswers(map[string]any{}, qs)) != 0 {
		t.Errorf("ChatAnswers() without answers is not empty")
	}
}
