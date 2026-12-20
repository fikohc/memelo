package service

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fikohc/memelo/telegram-service/conf"
	"github.com/fikohc/memelo/telegram-service/entity"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/google/uuid"
)

// recordingBot records what it is sent; fail makes a request fail, limit
// answers the first limit requests 429.
type recordingBot struct {
	mu    sync.Mutex
	sent  []tgbotapi.Chattable
	at    []time.Time
	fail  func(tgbotapi.Chattable) bool
	limit int
	msgId int
}

func (b *recordingBot) Send(c tgbotapi.Chattable) (tgbotapi.Message, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sent = append(b.sent, c)
	b.at = append(b.at, time.Now())
	if b.limit > 0 {
		b.limit--
		return tgbotapi.Message{}, &tgbotapi.Error{Code: 429, Message: "Too Many Requests", ResponseParameters: tgbotapi.ResponseParameters{RetryAfter: 1}}
	}
	if b.fail != nil && b.fail(c) {
		return tgbotapi.Message{}, errors.New("telegram down")
	}
	b.msgId++
	return tgbotapi.Message{MessageID: b.msgId}, nil
}

func (b *recordingBot) Sent() []tgbotapi.Chattable {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]tgbotapi.Chattable(nil), b.sent...)
}

// waitSent waits until the bot got n requests.
func waitSent(t *testing.T, b *recordingBot, n int) []tgbotapi.Chattable {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if sent := b.Sent(); len(sent) >= n || time.Now().After(deadline) {
			if len(sent) < n {
				t.Fatalf("bot got %d requests, want %d", len(sent), n)
			}
			return sent
		}
	}
}

type recordingStore struct {
	mu  sync.Mutex
	ids map[uuid.UUID]int
}

func (s *recordingStore) SetProgressMessage(_ context.Context, jobId uuid.UUID, messageId int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ids == nil {
		s.ids = map[uuid.UUID]int{}
	}
	s.ids[jobId] = messageId
	return nil
}

func (s *recordingStore) Id(jobId uuid.UUID) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ids[jobId]
}

func fastSender(t *testing.T, bot BotMessenger) *botSender {
	s := newBotSender(bot, &conf.TelegramConfig{ChatSendIntervalMs: 1, GroupSendIntervalMs: 1, SendsPerSecond: 100000})
	t.Cleanup(func() { _ = s.stop(context.Background()) })
	return s
}

func newProgress(t *testing.T, bot BotMessenger) (*JobProgress, *recordingStore) {
	store := &recordingStore{}
	return NewJobProgress(fastSender(t, bot), store, &conf.Config{Job: &conf.JobConfig{MaxAttempts: 5}}), store
}

func TestJobProgress_TextPerStatus(t *testing.T) {
	p, _ := newProgress(t, &recordingBot{})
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

func TestJobProgress_StartRepliesOnce_StoresTheMessageId(t *testing.T) {
	bot := &recordingBot{}
	p, store := newProgress(t, bot)
	j := &entity.Job{Id: uuid.New(), Source: entity.JobSourceTelegramFile, Status: entity.JobStatusNew, ChatId: 7, MessageId: 3}

	p.Start(context.Background(), j)
	p.Start(context.Background(), j)

	sent := waitSent(t, bot, 1)
	msg := sent[0].(tgbotapi.MessageConfig)
	if msg.ReplyToMessageID != 3 || msg.ChatID != 7 || msg.Text != "⏳ Queued…" {
		t.Errorf("message = %+v", msg)
	}
	if j.ProgressText != "⏳ Queued…" {
		t.Errorf("job progress text = %q", j.ProgressText)
	}
	for deadline := time.Now().Add(time.Second); store.Id(j.Id) != 1 && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
	}
	if id := store.Id(j.Id); id != 1 {
		t.Errorf("stored message id = %d, want 1", id)
	}
	time.Sleep(20 * time.Millisecond)
	if n := len(bot.Sent()); n != 1 {
		t.Fatalf("sent %d messages, want 1", n)
	}
}

// Edits queued before the reply was sent use its id once it is.
func TestJobProgress_EditsBeforeTheReplyIsSent_EditIt(t *testing.T) {
	bot := &recordingBot{}
	p, _ := newProgress(t, bot)
	j := &entity.Job{Id: uuid.New(), Source: entity.JobSourceTelegramFile, Status: entity.JobStatusNew, ChatId: 7, MessageId: 3}

	p.Start(context.Background(), j)
	j.Status = entity.JobStatusDownloading
	p.Show(context.Background(), j, "⏳ Downloading…", "")

	sent := waitSent(t, bot, 2)
	if edit, ok := sent[1].(tgbotapi.EditMessageTextConfig); !ok || edit.MessageID != 1 || edit.Text != "⏳ Downloading…" {
		t.Fatalf("want an edit of the reply (1), got %+v", sent[1])
	}
}

func TestJobProgress_ShowEditsOrRepliesWhenFinished(t *testing.T) {
	ctx := context.Background()

	bot := &recordingBot{}
	p, _ := newProgress(t, bot)
	running := &entity.Job{Id: uuid.New(), Status: entity.JobStatusStoring, ChatId: 7, MessageId: 3, ProgressMessageId: 9}
	p.Show(ctx, running, "⏳ Processing meme…", "")
	if edit, ok := waitSent(t, bot, 1)[0].(tgbotapi.EditMessageTextConfig); !ok || edit.MessageID != 9 || edit.Text != "⏳ Processing meme…" {
		t.Fatalf("want an edit of message 9, got %+v", bot.Sent()[0])
	}

	// No progress message: states are not shown, the result is replied.
	bot = &recordingBot{}
	p, _ = newProgress(t, bot)
	p.Show(ctx, &entity.Job{Id: uuid.New(), Status: entity.JobStatusStoring, ChatId: 7, MessageId: 3}, "x", "")
	p.Show(ctx, &entity.Job{Id: uuid.New(), Status: entity.JobStatusDone, ChatId: 7, MessageId: 3}, "result", parseMode)
	sent := waitSent(t, bot, 1)
	if msg, ok := sent[0].(tgbotapi.MessageConfig); len(sent) != 1 || !ok || msg.ReplyToMessageID != 3 || msg.Text != "result" || msg.ParseMode != parseMode {
		t.Fatalf("want only a reply with the result, got %+v", sent)
	}

	// A failed edit of a finished job falls back to a reply.
	bot = &recordingBot{fail: func(c tgbotapi.Chattable) bool { _, edit := c.(tgbotapi.EditMessageTextConfig); return edit }}
	p, _ = newProgress(t, bot)
	p.Show(ctx, &entity.Job{Id: uuid.New(), Status: entity.JobStatusFailed, ChatId: 7, MessageId: 3, ProgressMessageId: 9}, "❌ boom", "")
	sent = waitSent(t, bot, 2)
	if msg, ok := sent[1].(tgbotapi.MessageConfig); !ok || msg.Text != "❌ boom" {
		t.Fatalf("want a reply with the error, got %+v", sent[1])
	}
}
