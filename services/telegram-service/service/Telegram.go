package service

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/fikohc/memelo/telegram-service/conf"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

const (
	msgStartIntro = "Welcome to Memelo Bot!\n\n" +
		"Send me an image or video to save it as a meme.\n\n" +
		"Use inline mode to search your collection:"

	// WebhookPath is the path the webhook handler is served at, appended to webhook.ExternalUrl.
	WebhookPath = "/webhook"
)

type TelegramBotService interface {
	Handler() http.Handler
	RegisterWebhook() error
	Stop()
}

type TelegramBotServiceImpl struct {
	inline     InlineHandlerService
	message    MessageHandlerService
	bot        *tgbotapi.BotAPI
	sender     BotSender
	webhookCfg *conf.WebhookConfig
	log        *slog.Logger
	cancel     context.CancelFunc
}

func (s *TelegramBotServiceImpl) Handler() http.Handler {
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	updates := make(chan tgbotapi.Update, 100)
	go s.dispatchUpdates(ctx, updates)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var update tgbotapi.Update
		if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if m := update.Message; m != nil && !m.IsCommand() {
			// The job is stored before Telegram gets its 200: a message is
			// never lost, and a redelivered one finds its job.
			if err := s.submitMessage(r.Context(), m); err != nil {
				http.Error(w, "try again", http.StatusInternalServerError)
			}
			return
		}
		updates <- update
	})
}

// submitMessage makes a meme job of a message; a rejected message gets its
// reason as the reply. An error means the job was not stored.
func (s *TelegramBotServiceImpl) submitMessage(ctx context.Context, m *tgbotapi.Message) error {
	s.log.InfoContext(ctx, "Bot message request")
	s.log.DebugContext(ctx, "Bot message request details", "request", m)

	err := s.message.Submit(ctx, m)
	var rej *RejectedError
	if errors.As(err, &rej) {
		s.log.InfoContext(ctx, "Message rejected", "reason", rej.Reason)
		reply := tgbotapi.NewMessage(m.Chat.ID, rej.Reason)
		reply.ReplyToMessageID = m.MessageID
		s.sender.SendMessage(m.Chat.ID, reply, func(_ tgbotapi.Message, sendErr error) {
			if sendErr != nil {
				s.log.ErrorContext(ctx, "Failed to send rejection", "error", sendErr)
			}
		})
		return nil
	}
	if err != nil {
		s.log.ErrorContext(ctx, "Failed to submit message", "error", err)
	}
	return err
}

func (s *TelegramBotServiceImpl) RegisterWebhook() error {
	wh, err := tgbotapi.NewWebhook(strings.TrimRight(s.webhookCfg.ExternalUrl, "/") + WebhookPath)
	if err != nil {
		return err
	}
	_, err = s.bot.Request(wh)
	return err
}

// Stop halts update dispatching. The webhook is intentionally left registered:
// during a rolling update the new pod has already registered it,
// so deleting it here would unregister the new pod's webhook.
func (s *TelegramBotServiceImpl) Stop() {
	if s.cancel != nil {
		s.cancel()
	}
}

func (s *TelegramBotServiceImpl) dispatchUpdates(ctx context.Context, updates <-chan tgbotapi.Update) {
	s.log.InfoContext(ctx, "Authorized", "account", s.bot.Self.UserName)
	for {
		select {
		case <-ctx.Done():
			return
		case update := <-updates:
			if update.InlineQuery != nil {
				go s.handleInlineRequest(ctx, &update)
			} else if update.Message != nil {
				go s.handleCommand(ctx, update.Message)
			} else if update.ChosenInlineResult != nil {
				go s.handleChosenResult(ctx, &update)
			}
		}
	}
}

func (s *TelegramBotServiceImpl) handleCommand(ctx context.Context, requestMessage *tgbotapi.Message) {
	switch requestMessage.Command() {
	case "start":
		var userId int64
		if requestMessage.From != nil {
			userId = requestMessage.From.ID
		}
		var sb strings.Builder
		sb.WriteString(msgStartIntro)
		for _, line := range s.inline.HelpLines(ctx, userId) {
			sb.WriteString("\n• @")
			sb.WriteString(s.bot.Self.UserName)
			sb.WriteString(" ")
			sb.WriteString(line)
		}
		msg := tgbotapi.NewMessage(requestMessage.Chat.ID, sb.String())
		msg.ReplyToMessageID = requestMessage.MessageID
		s.sender.SendMessage(requestMessage.Chat.ID, msg, func(_ tgbotapi.Message, err error) {
			if err != nil {
				s.log.ErrorContext(ctx, "Failed to send start message", "error", err)
			}
		})
	default:
		s.log.InfoContext(ctx, "Unknown command", "command", requestMessage.Command())
	}
}

func (s *TelegramBotServiceImpl) handleInlineRequest(ctx context.Context, update *tgbotapi.Update) {
	s.log.InfoContext(ctx, "Bot inline request:",
		"query", update.InlineQuery.Query)

	s.log.DebugContext(ctx, "Bot inline request details:",
		"temp", update.InlineQuery)

	inlineResponse, err := s.inline.ProcessQuery(ctx, update.InlineQuery)
	if err != nil {
		s.log.ErrorContext(ctx, "failed to process inline query:", "error", err)
		return
	}
	s.log.DebugContext(ctx, "Bot inline response details:",
		"temp", inlineResponse)

	_, err = s.bot.Request(inlineResponse)
	if err != nil {
		s.log.ErrorContext(ctx, "Failed to send message to bot", "error", err)
		return
	}
}

func (s *TelegramBotServiceImpl) handleChosenResult(ctx context.Context, u *tgbotapi.Update) {
	s.log.InfoContext(ctx, "Bot choose result:",
		"query", u.ChosenInlineResult.Query,
		"resultId", u.ChosenInlineResult.ResultID)

	s.log.DebugContext(ctx, "Bot chosen result details:",
		"temp", u.ChosenInlineResult)

	err := s.inline.ProcessChosenInlineQuery(ctx, u.ChosenInlineResult)
	if err != nil {
		s.log.ErrorContext(ctx, "Failed to process chosen result", "error", err)
	}
}

func NewTelegramBot(config *conf.Config) *tgbotapi.BotAPI {
	bot, err := tgbotapi.NewBotAPI(config.Telegram.Token)
	if err != nil {
		slog.ErrorContext(context.Background(), "Bot api creation failed", "error", err)
		panic("bot api creation failed")
	}
	bot.Debug = config.Telegram.Debug
	return bot
}

func NewTelegramBotService(
	bot *tgbotapi.BotAPI,
	sender BotSender,
	inline InlineHandlerService,
	message MessageHandlerService,
	cfg *conf.Config,
) TelegramBotService {
	return &TelegramBotServiceImpl{
		bot:        bot,
		sender:     sender,
		inline:     inline,
		message:    message,
		webhookCfg: cfg.Webhook,
		log:        slog.With("service", "TelegramBotService"),
	}
}
