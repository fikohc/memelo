package service

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/fikohc/memelo/telegram-service/conf"
	"github.com/fikohc/memelo/telegram-service/entity"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/google/uuid"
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

// ProgressMessageStore records a job's progress message once it is sent.
type ProgressMessageStore interface {
	SetProgressMessage(ctx context.Context, jobId uuid.UUID, messageId int) error
}

const (
	progressStoreTimeout = 5 * time.Second
	// progressForgetAfter drops what this pod remembers of a job that went
	// on elsewhere; its row has the message id by then.
	progressForgetAfter = time.Hour
)

// progressMessage is a job's progress message as this pod knows it.
type progressMessage struct {
	// id is 0 while the message is being sent, -1 if sending it failed.
	id      int
	started time.Time
}

// JobProgress shows a job's state in the bot's reply to the user's message:
// NEW sends the reply, every later state edits it. Nothing blocks the job:
// messages go through the BotSender, and edits of one job replace each other
// while queued, so only its latest state is sent. The reply's message id
// arrives later; it is remembered here for the edits queued meanwhile and
// stored on the job's row for its later runs.
type JobProgress struct {
	sender      BotSender
	store       ProgressMessageStore
	maxAttempts int
	log         *slog.Logger

	mu       sync.Mutex
	messages map[uuid.UUID]*progressMessage
}

func NewJobProgress(sender BotSender, store ProgressMessageStore, cfg *conf.Config) *JobProgress {
	return &JobProgress{
		sender:      sender,
		store:       store,
		maxAttempts: cfg.Job.MaxAttempts,
		log:         slog.With("service", "JobProgress"),
		messages:    map[uuid.UUID]*progressMessage{},
	}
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

// Start queues the progress message of a new job; it does nothing if the
// job has one. If sending it fails no states are shown, and the result is
// sent as a new reply.
func (p *JobProgress) Start(_ context.Context, j *entity.Job) {
	if j.ProgressMessageId != 0 {
		return
	}
	jobId := j.Id
	p.mu.Lock()
	p.forgetOldLocked()
	if _, ok := p.messages[jobId]; ok {
		p.mu.Unlock()
		return
	}
	p.messages[jobId] = &progressMessage{started: time.Now()}
	p.mu.Unlock()

	text, mode := p.Text(j)
	// The message shows this text once sent: the engine compares with it.
	j.ProgressText = text
	msg := tgbotapi.NewMessage(j.ChatId, text)
	msg.ReplyToMessageID = j.MessageId
	msg.ParseMode = mode
	p.sender.SendMessage(j.ChatId, msg, func(sent tgbotapi.Message, err error) {
		if err != nil {
			p.log.Error("Send progress message failed", "jobId", jobId, "error", err)
			p.setId(jobId, -1)
			return
		}
		p.setId(jobId, sent.MessageID)
		ctx, cancel := context.WithTimeout(context.Background(), progressStoreTimeout)
		defer cancel()
		if err := p.store.SetProgressMessage(ctx, jobId, sent.MessageID); err != nil {
			// This pod still edits it; a later run elsewhere replies anew.
			p.log.Warn("Store progress message id failed", "jobId", jobId, "error", err)
		}
	})
}

// Show queues text for the job's progress message. A finished job's result
// must reach the user: without a progress message, or if the edit fails,
// it is sent as a new reply.
func (p *JobProgress) Show(_ context.Context, j *entity.Job, text string, parseMode string) {
	jobId, chatId, replyTo, known := j.Id, j.ChatId, j.MessageId, j.ProgressMessageId
	terminal, status := j.Status.Terminal(), j.Status
	if known == 0 && !p.started(jobId) && !terminal {
		return
	}
	reply := func() tgbotapi.Chattable {
		msg := tgbotapi.NewMessage(chatId, text)
		msg.ReplyToMessageID = replyTo
		msg.ParseMode = parseMode
		return msg
	}
	edited := false
	p.sender.Send(BotRequest{
		ChatId: chatId,
		Key:    "progress:" + jobId.String(),
		Build: func() tgbotapi.Chattable {
			id := known
			if id == 0 {
				id = p.id(jobId)
			}
			if id > 0 {
				edited = true
				edit := tgbotapi.NewEditMessageText(chatId, id, text)
				edit.ParseMode = parseMode
				return edit
			}
			if terminal {
				return reply()
			}
			return nil
		},
		Done: func(_ tgbotapi.Message, err error) {
			if terminal {
				p.forget(jobId)
			}
			if err == nil {
				return
			}
			if !edited || !terminal {
				p.log.Warn("Show job progress failed", "jobId", jobId, "status", status, "edit", edited, "error", err)
				return
			}
			p.log.Warn("Edit job result failed, replying anew", "jobId", jobId, "status", status, "error", err)
			p.sender.SendMessage(chatId, reply(), func(_ tgbotapi.Message, err error) {
				if err != nil {
					p.log.Error("Send job result failed", "jobId", jobId, "status", status, "error", err)
				}
			})
		},
	})
}

func (p *JobProgress) started(jobId uuid.UUID) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	m, ok := p.messages[jobId]
	return ok && m.id >= 0
}

func (p *JobProgress) id(jobId uuid.UUID) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if m, ok := p.messages[jobId]; ok {
		return m.id
	}
	return 0
}

func (p *JobProgress) setId(jobId uuid.UUID, id int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if m, ok := p.messages[jobId]; ok {
		m.id = id
	}
}

func (p *JobProgress) forget(jobId uuid.UUID) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.messages, jobId)
}

func (p *JobProgress) forgetOldLocked() {
	for id, m := range p.messages {
		if time.Since(m.started) > progressForgetAfter {
			delete(p.messages, id)
		}
	}
}
