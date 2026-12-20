package functional_test

import (
	"context"
	"errors"
	"fmt"
	commonservice "github.com/fikohc/memelo/common/service"
	"io"
	"math/rand/v2"
	"sync"
	"testing"
	"time"

	"github.com/fikohc/memelo/telegram-service/entity"
	"github.com/fikohc/memelo/telegram-service/service"
	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"
)

// forbiddenUser is not allowed to create memes.
const forbiddenUser int64 = 666

// --- Telegram bot -------------------------------------------------------------

// botCall is a message the bot sent or an edit of one.
type botCall struct {
	Edit      bool
	MessageId int // the edited message
	ReplyTo   int
	Text      string
	ParseMode string
}

type fakeBot struct {
	mu     sync.Mutex
	calls  map[int64][]botCall
	nextId int
	// failEdits makes edits in these chats fail.
	failEdits map[int64]bool
}

func (b *fakeBot) Send(c tgbotapi.Chattable) (tgbotapi.Message, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.calls == nil {
		b.calls = map[int64][]botCall{}
	}
	switch m := c.(type) {
	case tgbotapi.MessageConfig:
		b.calls[m.ChatID] = append(b.calls[m.ChatID], botCall{ReplyTo: m.ReplyToMessageID, Text: m.Text, ParseMode: m.ParseMode})
		b.nextId++
		return tgbotapi.Message{MessageID: b.nextId}, nil
	case tgbotapi.EditMessageTextConfig:
		b.calls[m.ChatID] = append(b.calls[m.ChatID], botCall{Edit: true, MessageId: m.MessageID, Text: m.Text, ParseMode: m.ParseMode})
		if b.failEdits[m.ChatID] {
			return tgbotapi.Message{}, errors.New("telegram: message can't be edited")
		}
		return tgbotapi.Message{MessageID: m.MessageID}, nil
	default:
		return tgbotapi.Message{}, fmt.Errorf("unexpected %T", c)
	}
}

func (b *fakeBot) FailEdits(chat int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.failEdits == nil {
		b.failEdits = map[int64]bool{}
	}
	b.failEdits[chat] = true
}

func (b *fakeBot) Calls(chat int64) []botCall {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]botCall(nil), b.calls[chat]...)
}

// waitChat waits until the chat's last call satisfies done: messages and
// edits are sent asynchronously, after the job's writes.
func waitChat(t *testing.T, chat int64, what string, done func(last botCall) bool) []botCall {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		calls := testBot.Calls(chat)
		if len(calls) > 0 && done(calls[len(calls)-1]) {
			return calls
		}
		if time.Now().After(deadline) {
			t.Fatalf("chat %d never showed %s: texts = %q", chat, what, testBot.Texts(chat))
		}
	}
}

// waitLastText waits until the chat's last text satisfies ok and returns it.
func waitLastText(t *testing.T, chat int64, what string, ok func(string) bool) string {
	t.Helper()
	calls := waitChat(t, chat, what, func(last botCall) bool { return ok(last.Text) })
	return calls[len(calls)-1].Text
}

// Texts are the texts the user saw in chat, in order.
func (b *fakeBot) Texts(chat int64) []string {
	var texts []string
	for _, c := range b.Calls(chat) {
		texts = append(texts, c.Text)
	}
	return texts
}

// --- storage-service and youtube-service behind Kafka ---------------------------

// sentRequest is a request a job sent.
type sentRequest struct {
	RequestId   uuid.UUID
	Kind        entity.RequestKind
	MediaType   string
	InputS3Path string
	YoutubeUrl  string
	// InputExisted: the input was in the temp bucket when the request was sent.
	InputExisted bool
}

// responder answers a request; nil withholds the answer.
type responder func(r sentRequest) *entity.JobResponse

type scenario struct {
	youtube responder
	storage responder
}

// fakeServices plays both services: requests are answered by the scenario of
// the job's chat, through the engine as the Kafka consumer would.
type fakeServices struct {
	mu        sync.Mutex
	scenarios map[int64]scenario
	sent      map[int64][]sentRequest
}

func (f *fakeServices) Set(chat int64, s scenario) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.scenarios == nil {
		f.scenarios = map[int64]scenario{}
	}
	f.scenarios[chat] = s
}

func (f *fakeServices) Sent(chat int64) []sentRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]sentRequest(nil), f.sent[chat]...)
}

func (f *fakeServices) Send(ctx context.Context, j *entity.Job) error {
	r := sentRequest{
		RequestId: *j.RequestId, Kind: j.RequestKind, MediaType: j.MediaType,
		InputS3Path: j.InputS3Path, YoutubeUrl: j.YoutubeUrl,
	}
	if r.InputS3Path != "" {
		_, err := testMinioClient.StatObject(ctx, testTempBucket, r.InputS3Path, minio.StatObjectOptions{})
		r.InputExisted = err == nil
	}

	f.mu.Lock()
	if f.sent == nil {
		f.sent = map[int64][]sentRequest{}
	}
	f.sent[j.ChatId] = append(f.sent[j.ChatId], r)
	s := f.scenarios[j.ChatId]
	f.mu.Unlock()

	answer := s.storage
	if r.Kind == entity.RequestKindYoutube {
		answer = s.youtube
	}
	if answer == nil {
		return nil
	}
	if resp := answer(r); resp != nil {
		go func() { _ = testEngine.HandleResponse(context.Background(), r.RequestId, resp) }()
	}
	return nil
}

func storedAs(state entity.ResponseState, memeId uuid.UUID) responder {
	return func(sentRequest) *entity.JobResponse {
		return &entity.JobResponse{State: state, MemeId: &memeId}
	}
}

func failedWith(state entity.ResponseState, reason string) responder {
	return func(sentRequest) *entity.JobResponse {
		return &entity.JobResponse{State: state, Error: reason}
	}
}

// --- Telegram file downloads, storage reads, permissions ------------------------

type fakeDownloader struct {
	mu       sync.Mutex
	files    map[string][]byte
	failures map[string]int
}

func (d *fakeDownloader) Put(fileId string, data []byte, failures int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.files == nil {
		d.files, d.failures = map[string][]byte{}, map[string]int{}
	}
	d.files[fileId], d.failures[fileId] = data, failures
}

func (d *fakeDownloader) Download(_ context.Context, fileId string, w io.Writer) error {
	d.mu.Lock()
	data, ok := d.files[fileId]
	fail := d.failures[fileId] > 0
	if fail {
		d.failures[fileId]--
	}
	d.mu.Unlock()
	if !ok {
		return fmt.Errorf("no file %s", fileId)
	}
	if fail {
		return errors.New("mtproto: connection reset")
	}
	_, err := w.Write(data)
	return err
}

// fakeStorage serves GetMeme; the other reads are not used by jobs.
type fakeStorage struct {
	service.StorageConnector
}

func memeText(id uuid.UUID) string { return "text of " + id.String()[:8] }

func (fakeStorage) GetMeme(_ context.Context, _ uuid.UUID, memeId uuid.UUID) (*entity.MemeCreateResult, error) {
	return &entity.MemeCreateResult{Id: memeId, Text: memeText(memeId), Caption: "caption"}, nil
}

type fakeSizeProber struct{}

func (fakeSizeProber) Size(context.Context, string) (int64, error) { return 0, errors.New("no url") }

type fakePermissions struct{}

func (fakePermissions) IsAllowed(_ context.Context, userId int64, _ string) bool {
	return userId != forbiddenUser
}

// --- helpers --------------------------------------------------------------------

func newChat() int64 { return rand.Int64N(1 << 40) }

func photoMessage(chat int64, msgId int, fileId string) *tgbotapi.Message {
	return &tgbotapi.Message{
		MessageID: msgId, From: &tgbotapi.User{ID: 1}, Chat: &tgbotapi.Chat{ID: chat},
		Photo: []tgbotapi.PhotoSize{{FileID: "small"}, {FileID: fileId, FileUniqueID: "u-" + fileId}},
	}
}

func textMessage(chat int64, msgId int, text string) *tgbotapi.Message {
	return &tgbotapi.Message{MessageID: msgId, From: &tgbotapi.User{ID: 1}, Chat: &tgbotapi.Chat{ID: chat}, Text: text}
}

func submit(t *testing.T, m *tgbotapi.Message) uuid.UUID {
	t.Helper()
	if err := testHandler.Submit(context.Background(), m); err != nil {
		t.Fatalf("submit: %v", err)
	}
	return service.JobIdOf(m.Chat.ID, m.MessageID)
}

// waitFor polls the job until cond holds.
func waitFor(t *testing.T, id uuid.UUID, what string, cond func(*entity.Job) bool) *entity.Job {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		j, err := testJobs.Get(context.Background(), id)
		if err == nil && cond(j) {
			return j
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %s never %s: last = %+v, err = %v", id, what, j, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func waitFinished(t *testing.T, id uuid.UUID) *entity.Job {
	t.Helper()
	return waitFor(t, id, "finished", func(j *entity.Job) bool { return j.Status.Terminal() })
}

func objectExists(t *testing.T, path string) bool {
	t.Helper()
	_, err := testMinioClient.StatObject(context.Background(), testTempBucket, path, minio.StatObjectOptions{})
	return err == nil
}

// jobObjectsLeft waits a little for the scheduler's cleanup, which runs on
// its next tick after a job finished, and returns the job's objects left in the temp
// bucket and in its ledger as reserved.
func jobObjectsLeft(t *testing.T, id uuid.UUID) (inBucket []string, reserved int) {
	t.Helper()
	ctx := context.Background()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		inBucket = nil
		for o := range testMinioClient.ListObjects(ctx, testTempBucket, minio.ListObjectsOptions{Prefix: commonservice.JobObjectPath(id, ""), Recursive: true}) {
			if o.Err == nil {
				inBucket = append(inBucket, o.Key)
			}
		}
		if err := testDb.QueryRow("SELECT count(*) FROM job_object WHERE job_id = $1 AND state = 'reserved'", id).Scan(&reserved); err != nil {
			t.Fatalf("count reserved objects: %v", err)
		}
		if (len(inBucket) == 0 && reserved == 0) || time.Now().After(deadline) {
			return inBucket, reserved
		}
	}
}
