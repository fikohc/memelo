package service

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"unicode/utf16"

	"github.com/fikohc/memelo/common/helper"
	"github.com/fikohc/memelo/telegram-service/conf"
	"github.com/fikohc/memelo/telegram-service/entity"
	"github.com/fikohc/memelo/telegram-service/service/job"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/google/uuid"
)

// MessageHandlerService turns a message sent to the bot into a meme job.
type MessageHandlerService interface {
	// Submit stores the job of message and starts it, once per message: a
	// redelivered webhook finds the job created already. A *RejectedError
	// is meant for the user; other errors are worth a webhook retry.
	Submit(ctx context.Context, message *tgbotapi.Message) error
}

const (
	parseMode    = "Markdown"
	msgForbidden = "You are not allowed to perform this action."

	// telegramMaxMessageLength is the Bot API limit for a message text,
	// counted in UTF-16 code units.
	telegramMaxMessageLength = 4096
	truncationSuffix         = "..."

	memeCreatedFormat = " Text: ```\n%s\n```\n" +
		" Caption: `%s`\n" +
		" Tags: `%s`\n" +
		" ID: `%s` \n" +
		" Status: `%s`"

	// duplicateStatus and newStatus are the CreateMemeStatus names shown
	// for an already stored meme and a new one.
	duplicateStatus = "STATUS_DUPLICATE"
	newStatus       = "STATUS_NEW"

	// noTags is shown for a meme without tags.
	noTags = "none"
)

// jobNamespace derives a job id from (chat, message), so each message makes
// one job.
var jobNamespace = uuid.MustParse("6f1c3b0e-6a52-4c8e-9a51-2a8f0c1d7e44")

// JobIdOf is the id of the job of a message.
func JobIdOf(chatId int64, messageId int) uuid.UUID {
	return uuid.NewSHA1(jobNamespace, fmt.Appendf(nil, "%d:%d", chatId, messageId))
}

// RejectedError is a message the bot does not make a meme of; its text is
// the reply to the user.
type RejectedError struct{ Reason string }

func (e *RejectedError) Error() string { return e.Reason }

func rejected(reason string) error { return &RejectedError{Reason: reason} }

type MessageHandlerResponse struct {
	Message   string
	ParseMode string
}

type MessageHandlerServiceImpl struct {
	engine            job.Engine
	permissionService PermissionService
	slogger           *slog.Logger
	staticAccountId   uuid.UUID
}

func (m *MessageHandlerServiceImpl) Submit(ctx context.Context, message *tgbotapi.Message) error {
	if message.From == nil {
		return rejected("message has no sender")
	}
	j, err := m.toJob(message)
	if err != nil {
		return err
	}
	if !m.permissionService.IsAllowed(ctx, message.From.ID, PermissionCreate) {
		return rejected(msgForbidden)
	}
	stored, created, err := m.engine.Submit(ctx, j)
	if err != nil {
		return fmt.Errorf("submit job: %w", err)
	}
	m.slogger.InfoContext(ctx, "Meme job accepted", "jobId", stored.Id, "source", stored.Source, "created", created, "status", stored.Status)
	return nil
}

// toJob builds the job of a photo, video, document or YouTube link.
func (m *MessageHandlerServiceImpl) toJob(message *tgbotapi.Message) (*entity.Job, error) {
	j := &entity.Job{
		Id:        JobIdOf(message.Chat.ID, message.MessageID),
		Source:    entity.JobSourceTelegramFile,
		AccountId: m.staticAccountId,
		ChatId:    message.Chat.ID,
		MessageId: message.MessageID,
		UserId:    message.From.ID,
	}
	switch {
	case message.Video != nil:
		j.MediaType, j.MimeType = entity.ResultTypeVideo, message.Video.MimeType
		j.FileId, j.FileUniqueId, j.CacheFileId = message.Video.FileID, message.Video.FileUniqueID, true
	case len(message.Photo) > 0:
		photo := message.Photo[len(message.Photo)-1]
		if photo.FileID == "" {
			return nil, rejected("message dont contain image")
		}
		j.MediaType, j.MimeType = entity.ResultTypeImage, "image/jpeg"
		j.FileId, j.FileUniqueId, j.CacheFileId = photo.FileID, photo.FileUniqueID, true
	case message.Document != nil:
		// A document's file_id is not accepted as a cached photo/video.
		mimeType := message.Document.MimeType
		switch {
		case mimeType == "":
			return nil, rejected("message has no mime type")
		case strings.HasPrefix(mimeType, "video/"):
			j.MediaType = entity.ResultTypeVideo
		case strings.HasPrefix(mimeType, "image/"):
			j.MediaType = entity.ResultTypeImage
		default:
			return nil, rejected("invalid mime type")
		}
		j.MimeType, j.FileId, j.FileUniqueId = mimeType, message.Document.FileID, message.Document.FileUniqueID
	case message.Text != "" && helper.IsYouTubeURL(message.Text):
		j.Source, j.MediaType, j.YoutubeUrl = entity.JobSourceYoutube, entity.ResultTypeVideo, message.Text
	default:
		return nil, rejected("message dont contain any media")
	}
	return j, nil
}

// memeCreatedResponse formats the reply to a created meme. If it exceeds the
// Telegram message limit, the extracted Text is shortened and ends with "...".
func memeCreatedResponse(result *entity.MemeCreateResult) *MessageHandlerResponse {
	tags := noTags
	if len(result.Tags) > 0 {
		tags = strings.Join(result.Tags, ", ")
	}
	format := func(text string) string {
		return fmt.Sprintf(memeCreatedFormat, text, result.Caption, tags, result.Id, result.DuplicateStatus)
	}

	message := format(result.Text)
	if over := utf16Len(message) - telegramMaxMessageLength; over > 0 {
		keep := utf16Len(result.Text) - over - utf16Len(truncationSuffix)
		message = format(truncateUtf16(result.Text, keep) + truncationSuffix)
	}

	return &MessageHandlerResponse{
		Message:   message,
		ParseMode: parseMode,
	}
}

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// truncateUtf16 returns the longest prefix of s that fits in limit UTF-16
// code units, never splitting a rune.
func truncateUtf16(s string, limit int) string {
	n := 0
	for i, r := range s {
		n += utf16.RuneLen(r)
		if n > limit {
			return s[:i]
		}
	}
	return s
}

func NewMessageHandlerService(engine job.Engine, permissionService PermissionService, cfg *conf.Config) MessageHandlerService {
	return &MessageHandlerServiceImpl{
		engine:            engine,
		permissionService: permissionService,
		slogger:           slog.With("service", "MessageHandlerService"),
		staticAccountId:   uuid.MustParse(cfg.UserAccount.StaticUuid),
	}
}
