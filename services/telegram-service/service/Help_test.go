package service

import (
	"strings"
	"testing"
)

func TestHelpMessage(t *testing.T) {
	lines := []string{"<query> — search", "/delete <query> — delete the chosen meme"}
	start := helpMessage("memebot", lines, false)
	for _, want := range []string{"Welcome", "@memebot <query> — search", "@memebot /delete", "/help"} {
		if !strings.Contains(start, want) {
			t.Errorf("start message lacks %q:\n%s", want, start)
		}
	}
	if strings.Contains(start, "-tag:") {
		t.Errorf("start message has the filter reference:\n%s", start)
	}

	help := helpMessage("memebot", lines[:1], true)
	for _, want := range []string{"/start", "/help", "@memebot <query> — search", "#image", "#video", "#<tag>", "-tag:<tag>", "-type:", "@memebot #cat"} {
		if !strings.Contains(help, want) {
			t.Errorf("help lacks %q:\n%s", want, help)
		}
	}
	if strings.Contains(help, "/delete") {
		t.Errorf("help lists a command the user may not use:\n%s", help)
	}
}

func TestBotCommands(t *testing.T) {
	cmds := botCommands().Commands
	if len(cmds) != 2 || cmds[0].Command != "start" || cmds[1].Command != "help" {
		t.Errorf("commands = %+v", cmds)
	}
}
