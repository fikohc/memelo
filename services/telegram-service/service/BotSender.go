package service

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/fikohc/memelo/telegram-service/conf"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"go.uber.org/fx"
	"golang.org/x/time/rate"
)

// Telegram's limits (Bot API FAQ): about one message per second in a chat,
// 20 per minute in a group, about 30 per second for the whole bot. Edits are
// paced the same way. Over them, a request is answered 429 with retry_after.
const (
	defaultChatInterval   = time.Second
	defaultGroupInterval  = 3 * time.Second
	defaultSendsPerSecond = 25
	defaultSendRetries    = 5
	// drainTimeout is how long a stopping pod keeps sending what is queued.
	drainTimeout = 10 * time.Second
)

var ErrSenderStopped = errors.New("bot sender stopped")

// BotRequest is a message or an edit for one chat.
type BotRequest struct {
	ChatId int64
	// Key, if set, makes the request replace a queued, unsent request of the
	// same chat and key, in its place in the queue: only the latest version
	// is sent. The replaced request's Done is not called.
	Key string
	// Build makes the request when its turn comes, so it can use the results
	// of the requests sent before it; nil sends nothing (Done is not called).
	Build func() tgbotapi.Chattable
	// Done, if set, gets the result once the request was sent or given up
	// on. It runs on the chat's sender before its next request is built.
	Done func(tgbotapi.Message, error)
}

// BotSender sends messages and edits without blocking the caller. Each chat
// has a FIFO queue, sent at most once per chat interval (longer for groups)
// and within a bot-wide rate; a request answered 429 waits retry_after and
// is sent again. Limits are per pod.
type BotSender interface {
	// Send queues r and returns at once.
	Send(r BotRequest)
	// SendMessage queues c for chatId; done may be nil.
	SendMessage(chatId int64, c tgbotapi.Chattable, done func(tgbotapi.Message, error))
}

type chatQueue struct {
	items []*BotRequest
}

type botSender struct {
	bot           BotMessenger
	chatInterval  time.Duration
	groupInterval time.Duration
	retries       int
	global        *rate.Limiter
	log           *slog.Logger

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu      sync.Mutex
	queues  map[int64]*chatQueue
	stopped bool
}

func NewBotSender(lc fx.Lifecycle, bot BotMessenger, cfg *conf.Config) BotSender {
	s := newBotSender(bot, cfg.Telegram)
	lc.Append(fx.Hook{OnStop: s.stop})
	return s
}

func newBotSender(bot BotMessenger, cfg *conf.TelegramConfig) *botSender {
	chat, group, perSecond, retries := defaultChatInterval, defaultGroupInterval, defaultSendsPerSecond, defaultSendRetries
	if cfg != nil {
		if cfg.ChatSendIntervalMs > 0 {
			chat = time.Duration(cfg.ChatSendIntervalMs) * time.Millisecond
		}
		if cfg.GroupSendIntervalMs > 0 {
			group = time.Duration(cfg.GroupSendIntervalMs) * time.Millisecond
		}
		if cfg.SendsPerSecond > 0 {
			perSecond = cfg.SendsPerSecond
		}
		if cfg.SendRetries > 0 {
			retries = cfg.SendRetries
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &botSender{
		bot:           bot,
		chatInterval:  chat,
		groupInterval: group,
		retries:       retries,
		global:        rate.NewLimiter(rate.Limit(perSecond), 1),
		log:           slog.With("service", "BotSender"),
		ctx:           ctx,
		cancel:        cancel,
		queues:        map[int64]*chatQueue{},
	}
}

func (s *botSender) SendMessage(chatId int64, c tgbotapi.Chattable, done func(tgbotapi.Message, error)) {
	s.Send(BotRequest{ChatId: chatId, Build: func() tgbotapi.Chattable { return c }, Done: done})
}

func (s *botSender) Send(r BotRequest) {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		if r.Done != nil {
			r.Done(tgbotapi.Message{}, ErrSenderStopped)
		}
		return
	}
	q, ok := s.queues[r.ChatId]
	if ok && r.Key != "" {
		for i, queued := range q.items {
			if queued.Key == r.Key {
				q.items[i] = &r
				s.mu.Unlock()
				return
			}
		}
	}
	if !ok {
		q = &chatQueue{}
		s.queues[r.ChatId] = q
		s.wg.Add(1)
		go s.run(r.ChatId, q)
	}
	q.items = append(q.items, &r)
	s.mu.Unlock()
}

// run sends a chat's queue in order and ends once it stayed empty for an
// interval, so a request queued just after the last one still waits.
func (s *botSender) run(chatId int64, q *chatQueue) {
	defer s.wg.Done()
	interval := s.chatInterval
	if chatId < 0 {
		// Groups, supergroups and channels have negative ids.
		interval = s.groupInterval
	}
	for {
		s.mu.Lock()
		if len(q.items) == 0 {
			delete(s.queues, chatId)
			s.mu.Unlock()
			return
		}
		r := q.items[0]
		q.items = q.items[1:]
		s.mu.Unlock()

		if s.deliver(r) {
			s.sleep(interval)
		}
	}
}

// deliver sends r, waiting out 429s; false if nothing was sent.
func (s *botSender) deliver(r *BotRequest) bool {
	c := r.Build()
	if c == nil {
		return false
	}
	for attempt := 0; ; attempt++ {
		if err := s.global.Wait(s.ctx); err != nil {
			s.done(r, tgbotapi.Message{}, ErrSenderStopped)
			return false
		}
		msg, err := s.bot.Send(c)
		if wait, limited := retryAfter(err); limited && attempt < s.retries {
			s.log.Warn("Telegram rate limit, waiting", "chatId", r.ChatId, "retryAfter", wait, "attempt", attempt+1)
			if !s.sleep(wait) {
				s.done(r, tgbotapi.Message{}, ErrSenderStopped)
				return true
			}
			continue
		}
		s.done(r, msg, err)
		return true
	}
}

func (s *botSender) done(r *BotRequest, msg tgbotapi.Message, err error) {
	if r.Done != nil {
		r.Done(msg, err)
		return
	}
	if err != nil {
		s.log.Warn("Telegram request failed", "chatId", r.ChatId, "error", err)
	}
}

// sleep waits d; false if the sender was stopped meanwhile.
func (s *botSender) sleep(d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-s.ctx.Done():
		return false
	}
}

// retryAfter is the wait a 429 asks for.
func retryAfter(err error) (time.Duration, bool) {
	var tgErr *tgbotapi.Error
	if !errors.As(err, &tgErr) || tgErr.RetryAfter <= 0 {
		return 0, false
	}
	return time.Duration(tgErr.RetryAfter) * time.Second, true
}

// stop refuses new requests, sends what is queued until drainTimeout or
// ctx ends, then drops the rest.
func (s *botSender) stop(ctx context.Context) error {
	s.mu.Lock()
	s.stopped = true
	s.mu.Unlock()

	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	case <-time.After(drainTimeout):
		s.log.Warn("Telegram requests still queued at shutdown, dropping them")
	}
	s.cancel()
	<-done
	return nil
}
