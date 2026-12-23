package service

import (
	"fmt"
	"strings"
	"testing"
)

func TestHelpMessage(t *testing.T) {
	lines := []string{"<query> — search your memes", "/delete <query> — delete the chosen meme"}
	start := helpMessage("memebot", lines, false)
	for _, want := range []string{"<b>Welcome", "<code>@memebot &lt;query&gt;</code> — search your memes",
		"<code>@memebot /delete &lt;query&gt;</code>", "/help", "/tags"} {
		if !strings.Contains(start, want) {
			t.Errorf("start message lacks %q:\n%s", want, start)
		}
	}
	if strings.Contains(start, "-tag:") {
		t.Errorf("start message has the filter reference:\n%s", start)
	}

	help := helpMessage("memebot", lines[:1], true)
	for _, want := range []string{"/start", "/help", "/tags", "<code>#image</code>", "<code>#tag</code>",
		"<code>-tag:tag</code>", "<code>@memebot #cat</code>", "<code>@memebot funny dog -tag:cat -tag:meme</code>"} {
		if !strings.Contains(help, want) {
			t.Errorf("help lacks %q:\n%s", want, help)
		}
	}
	if strings.Contains(help, "/delete") {
		t.Errorf("help lists a command the user may not use:\n%s", help)
	}
	// Every #word is inside <code>, so Telegram makes no hashtag links.
	for _, part := range strings.Split(help, "<code>") {
		if _, outside, ok := strings.Cut(part, "</code>"); ok && strings.Contains(outside, " #") {
			t.Errorf("a #word outside <code>: %q", outside)
		}
	}
}

func TestTagsMessages(t *testing.T) {
	if got := tagsMessages(nil); len(got) != 1 || got[0] != msgNoTags {
		t.Errorf("no tags: %v", got)
	}
	got := tagsMessages([]string{"cat", "a<b"})
	if len(got) != 1 || !strings.Contains(got[0], "(2)") ||
		!strings.Contains(got[0], "<code>#cat</code> <code>#a&lt;b</code>") {
		t.Errorf("tags: %v", got)
	}

	many := make([]string, 600)
	for i := range many {
		many[i] = fmt.Sprintf("tag-number-%03d", i)
	}
	msgs := tagsMessages(many)
	total := 0
	for _, m := range msgs {
		if len(m) > tagsMessageLimit {
			t.Errorf("message of %d bytes", len(m))
		}
		total += strings.Count(m, "<code>#tag-number-")
	}
	if len(msgs) < 2 || total != 600 {
		t.Errorf("%d messages with %d tags, want several with all 600", len(msgs), total)
	}
}

func TestBotCommands(t *testing.T) {
	var names []string
	for _, c := range botCommands().Commands {
		names = append(names, c.Command)
	}
	if strings.Join(names, ",") != "start,help,tags" {
		t.Errorf("commands = %v", names)
	}
}
