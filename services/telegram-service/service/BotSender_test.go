package service

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fikohc/memelo/telegram-service/conf"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

// blockingBot blocks every Send until release is closed.
type blockingBot struct {
	recordingBot
	release chan struct{}
}

func (b *blockingBot) Send(c tgbotapi.Chattable) (tgbotapi.Message, error) {
	<-b.release
	return b.recordingBot.Send(c)
}

func TestBotSender_DoesNotBlockTheCaller(t *testing.T) {
	bot := &blockingBot{release: make(chan struct{})}
	s := fastSender(t, bot)
	start := time.Now()
	for i := 0; i < 5; i++ {
		s.SendMessage(7, tgbotapi.NewMessage(7, "x"), nil)
	}
	if d := time.Since(start); d > 50*time.Millisecond {
		t.Fatalf("Send blocked for %s", d)
	}
	close(bot.release)
	waitSent(t, &bot.recordingBot, 5)
}

func TestBotSender_PacesEachChat_ChatsInParallel(t *testing.T) {
	bot := &recordingBot{}
	s := newBotSender(bot, &conf.TelegramConfig{ChatSendIntervalMs: 100, GroupSendIntervalMs: 300, SendsPerSecond: 100000})
	t.Cleanup(func() { _ = s.stop(context.Background()) })

	for i := 0; i < 3; i++ {
		s.SendMessage(7, tgbotapi.NewMessage(7, "private"), nil)
	}
	s.SendMessage(-100, tgbotapi.NewMessage(-100, "group 1"), nil)
	s.SendMessage(-100, tgbotapi.NewMessage(-100, "group 2"), nil)
	waitSent(t, bot, 5)

	bot.mu.Lock()
	defer bot.mu.Unlock()
	var private, group []time.Time
	for i, c := range bot.sent {
		if c.(tgbotapi.MessageConfig).ChatID == 7 {
			private = append(private, bot.at[i])
		} else {
			group = append(group, bot.at[i])
		}
	}
	for i := 1; i < len(private); i++ {
		if gap := private[i].Sub(private[i-1]); gap < 90*time.Millisecond {
			t.Errorf("private chat: gap %s, want at least the chat interval", gap)
		}
	}
	if gap := group[1].Sub(group[0]); gap < 290*time.Millisecond {
		t.Errorf("group: gap %s, want at least the group interval", gap)
	}
	if group[0].Sub(private[0]) > 50*time.Millisecond {
		t.Errorf("the group waited for the private chat: chats must not wait for each other")
	}
}

func TestBotSender_SameKeyQueued_OnlyLatestSent(t *testing.T) {
	bot := &blockingBot{release: make(chan struct{})}
	s := fastSender(t, bot)
	s.SendMessage(7, tgbotapi.NewMessage(7, "first"), nil) // in flight, blocks the chat
	time.Sleep(20 * time.Millisecond)
	var doneCalls atomic.Int32
	for _, text := range []string{"a", "b", "c"} {
		s.Send(BotRequest{ChatId: 7, Key: "progress", Build: func() tgbotapi.Chattable { return tgbotapi.NewMessage(7, text) },
			Done: func(tgbotapi.Message, error) { doneCalls.Add(1) }})
	}
	s.SendMessage(7, tgbotapi.NewMessage(7, "other"), nil)
	close(bot.release)

	sent := waitSent(t, &bot.recordingBot, 3)
	time.Sleep(30 * time.Millisecond)
	var texts []string
	for _, c := range bot.Sent() {
		texts = append(texts, c.(tgbotapi.MessageConfig).Text)
	}
	if len(texts) != 3 || texts[0] != "first" || texts[1] != "c" || texts[2] != "other" {
		t.Fatalf("sent %q (of %d), want first, c (in a's place), other", texts, len(sent))
	}
	if n := doneCalls.Load(); n != 1 {
		t.Errorf("done called %d times, want once (for the request sent)", n)
	}
}

func TestBotSender_RateLimited_WaitsRetryAfterAndResends(t *testing.T) {
	bot := &recordingBot{limit: 1}
	s := fastSender(t, bot)
	result := make(chan error, 1)
	start := time.Now()
	s.SendMessage(7, tgbotapi.NewMessage(7, "x"), func(_ tgbotapi.Message, err error) { result <- err })

	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("err = %v, want sent after the retry", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("never sent")
	}
	if d := time.Since(start); d < 900*time.Millisecond {
		t.Errorf("re-sent after %s, want retry_after (1s)", d)
	}
	if n := len(bot.Sent()); n != 2 {
		t.Errorf("sent %d times, want 2", n)
	}
}

func TestBotSender_OtherErrors_NotRetried(t *testing.T) {
	bot := &recordingBot{fail: func(tgbotapi.Chattable) bool { return true }}
	s := fastSender(t, bot)
	result := make(chan error, 1)
	s.SendMessage(7, tgbotapi.NewMessage(7, "x"), func(_ tgbotapi.Message, err error) { result <- err })
	if err := <-result; err == nil {
		t.Fatal("want the error")
	}
	if n := len(bot.Sent()); n != 1 {
		t.Errorf("sent %d times, want 1", n)
	}
}

func TestBotSender_Stop_DrainsQueue_ThenRefuses(t *testing.T) {
	bot := &recordingBot{}
	s := newBotSender(bot, &conf.TelegramConfig{ChatSendIntervalMs: 20, SendsPerSecond: 100000})
	for i := 0; i < 3; i++ {
		s.SendMessage(7, tgbotapi.NewMessage(7, "x"), nil)
	}
	if err := s.stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := len(bot.Sent()); n != 3 {
		t.Errorf("sent %d before stopping, want all 3", n)
	}
	var got error
	s.SendMessage(7, tgbotapi.NewMessage(7, "late"), func(_ tgbotapi.Message, err error) { got = err })
	if !errors.Is(got, ErrSenderStopped) {
		t.Errorf("after stop: err = %v, want ErrSenderStopped", got)
	}
}

func TestRetryAfter(t *testing.T) {
	if d, ok := retryAfter(&tgbotapi.Error{Code: 429, ResponseParameters: tgbotapi.ResponseParameters{RetryAfter: 3}}); !ok || d != 3*time.Second {
		t.Errorf("429: %s %v", d, ok)
	}
	if _, ok := retryAfter(&tgbotapi.Error{Code: 400}); ok {
		t.Error("400 is not a rate limit")
	}
	if _, ok := retryAfter(errors.New("x")); ok {
		t.Error("a plain error is not a rate limit")
	}
}
