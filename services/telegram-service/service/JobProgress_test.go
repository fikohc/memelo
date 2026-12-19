package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/fikohc/memelo/telegram-service/conf"
	"github.com/fikohc/memelo/telegram-service/entity"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

type recordingBot struct {
	sent  []tgbotapi.Chattable
	fail  func(tgbotapi.Chattable) bool
	msgId int
}

func (b *recordingBot) Send(c tgbotapi.Chattable) (tgbotapi.Message, error) {
	b.sent = append(b.sent, c)
	if b.fail != nil && b.fail(c) {
		return tgbotapi.Message{}, errors.New("telegram down")
	}
	b.msgId++
	return tgbotapi.Message{MessageID: b.msgId}, nil
}

func newProgress(bot BotMessenger) *JobProgress {
	return NewJobProgress(bot, &conf.Config{Job: &conf.JobConfig{MaxAttempts: 5}})
}

func TestJobProgress_TextPerStatus(t *testing.T) {
	p := newProgress(&recordingBot{})
	cases := []struct {
		job  entity.Job
		want string
	}{
		{entity.Job{Source: entity.JobSourceTelegramFile, Status: entity.JobStatusNew}, "⏳ Queued…"},
		{entity.Job{Source: entity.JobSourceTelegramFile, Status: entity.JobStatusDownloading}, "⏳ Downloading…"},
		{entity.Job{Source: entity.JobSourceYoutube, Status: entity.JobStatusDownloading}, "⏳ Downloading from YouTube…"},
		{entity.Job{Source: entity.JobSourceYoutube, Status: entity.JobStatusStoring, Attempts: 2}, "⏳ Processing meme… (retry 2/4)"},
		{entity.Job{Source: entity.JobSourceYoutube, Status: entity.JobStatusReplying}, "⏳ Finishing…"},
		{entity.Job{Status: entity.JobStatusFailed, Error: "boom"}, "❌ boom"},
		{entity.Job{Status: entity.JobStatusDone, ResultText: "result"}, "result"},
		{entity.Job{Status: entity.JobStatusDone, ProgressText: "shown before"}, "shown before"},
	}
	for _, c := range cases {
		if got, _ := p.Text(&c.job); got != c.want {
			t.Errorf("%s/%s: text = %q, want %q", c.job.Source, c.job.Status, got, c.want)
		}
	}
	long := entity.Job{Status: entity.JobStatusFailed, Error: strings.Repeat("я", 5000)}
	if got, _ := p.Text(&long); utf16Len(got) > telegramMaxMessageLength {
		t.Errorf("error text length %d exceeds the Telegram limit", utf16Len(got))
	}
}

func TestJobProgress_StartRepliesOnce(t *testing.T) {
	bot := &recordingBot{}
	p := newProgress(bot)
	j := &entity.Job{Source: entity.JobSourceTelegramFile, Status: entity.JobStatusNew, ChatId: 7, MessageId: 3}

	p.Start(context.Background(), j)
	p.Start(context.Background(), j)

	if len(bot.sent) != 1 {
		t.Fatalf("sent %d messages, want 1", len(bot.sent))
	}
	msg := bot.sent[0].(tgbotapi.MessageConfig)
	if msg.ReplyToMessageID != 3 || msg.ChatID != 7 || msg.Text != "⏳ Queued…" {
		t.Errorf("message = %+v", msg)
	}
	if j.ProgressMessageId != 1 || j.ProgressText != "⏳ Queued…" {
		t.Errorf("job progress = %d %q", j.ProgressMessageId, j.ProgressText)
	}
}

func TestJobProgress_ShowEditsOrRepliesWhenFinished(t *testing.T) {
	ctx := context.Background()

	bot := &recordingBot{}
	p := newProgress(bot)
	running := &entity.Job{Status: entity.JobStatusStoring, ChatId: 7, MessageId: 3, ProgressMessageId: 9}
	p.Show(ctx, running, "⏳ Processing meme…", "")
	if edit, ok := bot.sent[0].(tgbotapi.EditMessageTextConfig); !ok || edit.MessageID != 9 || edit.Text != "⏳ Processing meme…" {
		t.Fatalf("want an edit of message 9, got %+v", bot.sent[0])
	}

	// No progress message: states are not shown, the result is replied.
	bot = &recordingBot{}
	p = newProgress(bot)
	p.Show(ctx, &entity.Job{Status: entity.JobStatusStoring, ChatId: 7, MessageId: 3}, "x", "")
	if len(bot.sent) != 0 {
		t.Fatalf("a running job without a progress message must send nothing, sent %d", len(bot.sent))
	}
	p.Show(ctx, &entity.Job{Status: entity.JobStatusDone, ChatId: 7, MessageId: 3}, "result", parseMode)
	if msg, ok := bot.sent[0].(tgbotapi.MessageConfig); !ok || msg.ReplyToMessageID != 3 || msg.Text != "result" || msg.ParseMode != parseMode {
		t.Fatalf("want a reply with the result, got %+v", bot.sent[0])
	}

	// A failed edit of a finished job falls back to a reply.
	bot = &recordingBot{fail: func(c tgbotapi.Chattable) bool { _, edit := c.(tgbotapi.EditMessageTextConfig); return edit }}
	p = newProgress(bot)
	p.Show(ctx, &entity.Job{Status: entity.JobStatusFailed, ChatId: 7, MessageId: 3, ProgressMessageId: 9}, "❌ boom", "")
	if len(bot.sent) != 2 {
		t.Fatalf("want an edit and a reply, sent %d", len(bot.sent))
	}
	if msg, ok := bot.sent[1].(tgbotapi.MessageConfig); !ok || msg.Text != "❌ boom" {
		t.Fatalf("want a reply with the error, got %+v", bot.sent[1])
	}
}
