package decision

import (
	"fmt"
	"strings"
)

// A chat model (the extractor's kind of LLM) can stand in for a decision
// model: it gets the questions in its prompt and answers them all with one
// forced tool call, a probability per question key. Its probabilities are
// the model's own estimates, not calibrated like a decision model's.

// ChatToolName is the tool the chat model must call.
const ChatToolName = "assign_tags"

// ChatToolDescription describes the tool to the chat model.
const ChatToolDescription = "Report for every question key the probability (0 to 1) that the answer is yes."

// Tool argument names.
const (
	ChatAnswersProp     = "answers"
	ChatKeyProp         = "key"
	ChatProbabilityProp = "probability"
)

// DefaultChatPrompt is the chat prompt when none is configured.
const DefaultChatPrompt = "You tag memes. Look at the image and answer every question below with the " +
	"probability (from 0 to 1) that the answer is yes. Answer each question independently, " +
	"and give a high probability only when the image clearly fits. Call " + ChatToolName +
	" once with an answer for every question key."

// ChatPrompt is the prompt text of a chat request: the instructions, what is
// known about the image, then one line per question.
func ChatPrompt(prompt string, hint string, questions []Question) string {
	var sb strings.Builder
	sb.WriteString(prompt)
	if hint != "" {
		sb.WriteString("\n\nKnown about the image:\n")
		sb.WriteString(hint)
	}
	sb.WriteString("\n\nQuestions:\n")
	for _, q := range questions {
		_, _ = fmt.Fprintf(&sb, "- %s: %s (yes: %s; no: %s)\n", q.Key, q.Instructions, q.TrueDesc, q.FalseDesc)
	}
	return sb.String()
}

// ChatAnswers maps the arguments of the tool call to answers. Keys that
// were not asked, and malformed entries, are dropped; probabilities are
// clamped to [0, 1].
func ChatAnswers(args map[string]any, questions []Question) map[string]Answer {
	asked := make(map[string]bool, len(questions))
	for _, q := range questions {
		asked[q.Key] = true
	}
	items, _ := args[ChatAnswersProp].([]any)
	answers := make(map[string]Answer, len(items))
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		key, _ := m[ChatKeyProp].(string)
		p, ok := m[ChatProbabilityProp].(float64)
		if !ok || !asked[key] {
			continue
		}
		answers[key] = Answer{Probability: min(max(p, 0), 1)}
	}
	return answers
}
