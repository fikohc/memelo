package service

import (
	"context"
	"html"
	"strconv"
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

// The bot's help texts are HTML: commands and examples are <code>, so
// Telegram neither turns #words into hashtag links nor /words into command
// links, and a tap copies them.
const (
	msgStartIntro = "<b>Welcome to Memelo Bot!</b>\n\n" +
		"Send me an image, a video or a YouTube link to save it as a meme. " +
		"I read its text and tag it automatically.\n\n" +
		"<b>Search</b> your memes in any chat by typing my name:"
	msgStartOutro = "\n\nSend /help for all commands and search filters, /tags for the tags."

	msgHelpIntro = "<b>Memelo Bot</b>\n\n" +
		"<b>Chat commands</b>\n" +
		"/start — welcome and quick start\n" +
		"/help — this reference\n" +
		"/tags — all tags you can search for\n" +
		"Send an image, a video or a YouTube link — save it as a meme\n\n" +
		"<b>Inline commands</b> — type them in any chat:"
	msgHelpFilters = "\n\n<b>Search filters</b>\n" +
		"<code>#image</code> <code>#video</code> — only images or only videos\n" +
		"<code>#tag</code> — memes with that tag; any number, only at the start of the query\n" +
		"<code>-tag:tag</code> — memes with that tag; any number, anywhere\n" +
		"<code>-type:image</code> <code>-type:video</code> — the same, anywhere in the query\n" +
		"A meme must have every tag; the rest of the query is searched as text.\n\n" +
		"<b>Examples</b> — tap to copy"
	msgNoTags = "No tags yet."
	// tagsMessageLimit keeps a /tags message under Telegram's 4096 characters.
	tagsMessageLimit = 3800
)

var helpExamples = []string{"#cat", "#video #cat dancing", "funny dog -tag:cat -tag:meme"}

// botCommands is the menu Telegram shows when a user types "/".
func botCommands() tgbotapi.SetMyCommandsConfig {
	return tgbotapi.NewSetMyCommands(
		tgbotapi.BotCommand{Command: cmdStart, Description: "Welcome and quick start"},
		tgbotapi.BotCommand{Command: cmdHelp, Description: "Commands and search filters"},
		tgbotapi.BotCommand{Command: cmdTags, Description: "All tags you can search for"},
	)
}

func code(s string) string { return "<code>" + html.EscapeString(s) + "</code>" }

// inlineLine renders a processor's help text ("<usage> — <what>") with the
// usage as code after the bot's name.
func inlineLine(botName, line string) string {
	usage, what, ok := strings.Cut(line, " — ")
	if !ok {
		return code("@" + botName + " " + line)
	}
	return code("@"+botName+" "+usage) + " — " + html.EscapeString(what)
}

// helpMessage is the /start welcome, or with full the /help reference. lines
// are the inline commands the user may use.
func helpMessage(botName string, lines []string, full bool) string {
	var sb strings.Builder
	if full {
		sb.WriteString(msgHelpIntro)
	} else {
		sb.WriteString(msgStartIntro)
	}
	for _, line := range lines {
		sb.WriteString("\n" + inlineLine(botName, line))
	}
	if !full {
		sb.WriteString(msgStartOutro)
		return sb.String()
	}
	sb.WriteString(msgHelpFilters)
	for _, ex := range helpExamples {
		sb.WriteString("\n" + code("@"+botName+" "+ex))
	}
	return sb.String()
}

// tagsMessages lists the tags as #tag codes, split into messages that fit.
func tagsMessages(tags []string) []string {
	if len(tags) == 0 {
		return []string{msgNoTags}
	}
	var msgs []string
	var sb strings.Builder
	header := "<b>Tags</b> (" + strconv.Itoa(len(tags)) + ") — search with <code>#tag</code> or <code>-tag:tag</code>\n\n"
	sb.WriteString(header)
	for _, t := range tags {
		item := code("#" + t)
		if sb.Len()+len(item)+1 > tagsMessageLimit {
			msgs = append(msgs, strings.TrimRight(sb.String(), " "))
			sb.Reset()
		}
		sb.WriteString(item + " ")
	}
	return append(msgs, strings.TrimRight(sb.String(), " "))
}

func senderId(m *tgbotapi.Message) int64 {
	if m.From == nil {
		return 0
	}
	return m.From.ID
}

// replyHTML replies to a command message with an HTML text.
func (s *TelegramBotServiceImpl) replyHTML(ctx context.Context, m *tgbotapi.Message, command, text string) {
	msg := tgbotapi.NewMessage(m.Chat.ID, text)
	msg.ParseMode = tgbotapi.ModeHTML
	msg.ReplyToMessageID = m.MessageID
	msg.DisableWebPagePreview = true
	s.sender.SendMessage(m.Chat.ID, msg, func(_ tgbotapi.Message, err error) {
		if err != nil {
			s.log.ErrorContext(ctx, "Failed to send "+command+" message", "error", err)
		}
	})
}

// replyTags answers /tags with the vocabulary, for users who may search.
func (s *TelegramBotServiceImpl) replyTags(ctx context.Context, m *tgbotapi.Message) {
	if !s.permission.IsAllowed(ctx, senderId(m), PermissionSearch) {
		s.log.InfoContext(ctx, "tags: not allowed", "userId", senderId(m))
		return
	}
	tags, err := s.storage.ListTags(ctx)
	if err != nil {
		s.log.ErrorContext(ctx, "tags: list failed", "error", err)
		s.replyHTML(ctx, m, cmdTags, "Could not load the tags, try again later.")
		return
	}
	for _, text := range tagsMessages(tags) {
		s.replyHTML(ctx, m, cmdTags, text)
	}
}
