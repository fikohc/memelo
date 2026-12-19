package service

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/fikohc/memelo/telegram-service/conf"
	"github.com/fikohc/memelo/telegram-service/entity"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

// BotMessenger sends Bot API requests; *tgbotapi.BotAPI implements it.
type BotMessenger interface {
	Send(c tgbotapi.Chattable) (tgbotapi.Message, error)
}

const failedPrefix = "❌ "

// progressTexts is what the progress message shows while a job is in a
// status, per source. DONE shows the result, FAILED the error.
var progressTexts = map[entity.JobSource]map[entity.JobStatus]string{
	entity.JobSourceTelegramFile: {
		entity.JobStatusNew:         "⏳ Queued…",
		entity.JobStatusDownloading: "⏳ Downloading…",
		entity.JobStatusStoring:     "⏳ Processing meme…",
		entity.JobStatusReplying:    "⏳ Finishing…",
	},
	entity.JobSourceYoutube: {
		entity.JobStatusNew:         "⏳ Queued…",
		entity.JobStatusDownloading: "⏳ Downloading from YouTube…",
		entity.JobStatusStoring:     "⏳ Processing meme…",
		entity.JobStatusReplying:    "⏳ Finishing…",
	},
}

// JobProgress shows a job's state in the bot's reply to the user's message:
// NEW sends the reply, every later state edits it.
type JobProgress struct {
	bot         BotMessenger
	maxAttempts int
	log         *slog.Logger
}

func NewJobProgress(bot BotMessenger, cfg *conf.Config) *JobProgress {
	return &JobProgress{bot: bot, maxAttempts: cfg.Job.MaxAttempts, log: slog.With("service", "JobProgress")}
}

func (p *JobProgress) Text(j *entity.Job) (string, string) {
	switch j.Status {
	case entity.JobStatusDone:
		if j.ResultText == "" {
			// Nothing new to show (the result was shown before a restart).
			return j.ProgressText, parseMode
		}
		return j.ResultText, parseMode
	case entity.JobStatusFailed:
		return truncateUtf16(failedPrefix+j.Error, telegramMaxMessageLength), ""
	}
	text := progressTexts[j.Source][j.Status]
	if text == "" {
		text = "⏳ " + string(j.Status) + "…"
	}
	if j.Attempts > 0 {
		text += fmt.Sprintf(" (retry %d/%d)", j.Attempts, p.maxAttempts-1)
	}
	return text, ""
}

// Start sends the progress message of a new job; it does nothing if the job
// has one. A failed send leaves ProgressMessageId 0: no states are shown, and
// the result is sent as a new reply.
func (p *JobProgress) Start(ctx context.Context, j *entity.Job) {
	if j.ProgressMessageId != 0 {
		return
	}
	text, mode := p.Text(j)
	msg := tgbotapi.NewMessage(j.ChatId, text)
	msg.ReplyToMessageID = j.MessageId
	msg.ParseMode = mode
	sent, err := p.bot.Send(msg)
	if err != nil {
		p.log.ErrorContext(ctx, "Send progress message failed", "jobId", j.Id, "error", err)
		return
	}
	j.ProgressMessageId = sent.MessageID
	j.ProgressText = text
}

func (p *JobProgress) Show(ctx context.Context, j *entity.Job, text string, parseMode string) {
	if j.ProgressMessageId != 0 {
		edit := tgbotapi.NewEditMessageText(j.ChatId, j.ProgressMessageId, text)
		edit.ParseMode = parseMode
		_, err := p.bot.Send(edit)
		if err == nil {
			return
		}
		p.log.WarnContext(ctx, "Edit progress message failed", "jobId", j.Id, "status", j.Status, "error", err)
	}
	if !j.Status.Terminal() {
		return
	}
	// The result must reach the user: reply anew.
	msg := tgbotapi.NewMessage(j.ChatId, text)
	msg.ReplyToMessageID = j.MessageId
	msg.ParseMode = parseMode
	if _, err := p.bot.Send(msg); err != nil {
		p.log.ErrorContext(ctx, "Send job result failed", "jobId", j.Id, "status", j.Status, "error", err)
	}
}
