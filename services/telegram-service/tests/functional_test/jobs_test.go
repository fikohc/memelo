package functional_test

import (
	"context"
	"errors"
	commonservice "github.com/fikohc/memelo/common/service"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fikohc/memelo/telegram-service/entity"
	"github.com/fikohc/memelo/telegram-service/service"
	tgstorage "github.com/fikohc/memelo/telegram-service/storage"
	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"
)

const youtubeUrl = "https://www.youtube.com/watch?v=dQw4w9WgXcQ"

func TestImageJob_ShowsEachStateAndCleansUp(t *testing.T) {
	chat, memeId := newChat(), uuid.New()
	testDownloader.Put("img-1", []byte("jpeg bytes"), 0)
	testServices.Set(chat, scenario{storage: storedAs(entity.ResponseStateDone, memeId)})

	id := submit(t, photoMessage(chat, 10, "img-1"))
	j := waitFinished(t, id)

	if j.Status != entity.JobStatusDone || j.MemeId == nil || *j.MemeId != memeId || j.Duplicate {
		t.Fatalf("job = %s meme %v duplicate %v error %q; want done with meme %s", j.Status, j.MemeId, j.Duplicate, j.Error, memeId)
	}

	calls := waitChat(t, chat, "the result", func(last botCall) bool { return strings.Contains(last.Text, memeId.String()) })
	j, _ = testJobs.Get(context.Background(), id)
	if calls[0].Edit || calls[0].ReplyTo != 10 || calls[0].Text != "⏳ Queued…" {
		t.Errorf("the progress message must be a reply to the user's message: %+v", calls[0])
	}
	if j.ProgressMessageId == 0 {
		t.Fatal("the progress message id must be stored on the job")
	}
	// States shown for less than an edit takes are skipped; the others are
	// shown in order, as edits of the progress message.
	wantTexts := []string{"⏳ Downloading…", "⏳ Processing meme…", "⏳ Finishing…"}
	next := 0
	for i, c := range calls[1:] {
		if !c.Edit || c.MessageId != j.ProgressMessageId {
			t.Errorf("call %d must edit the progress message %d: %+v", i+1, j.ProgressMessageId, c)
		}
		if i == len(calls)-2 {
			break
		}
		for next < len(wantTexts) && wantTexts[next] != c.Text {
			next++
		}
		if next == len(wantTexts) {
			t.Errorf("texts = %q, want states in the order %q", testBot.Texts(chat), wantTexts)
			break
		}
	}
	result := calls[len(calls)-1]
	if !result.Edit || !strings.Contains(result.Text, memeText(memeId)) || !strings.Contains(result.Text, "STATUS_NEW") ||
		!strings.Contains(result.Text, memeId.String()) || result.ParseMode != "Markdown" {
		t.Errorf("result = %+v, want the meme text, id and STATUS_NEW in Markdown", result)
	}

	sent := testServices.Sent(chat)
	if len(sent) != 1 || sent[0].Kind != entity.RequestKindStorage || sent[0].MediaType != entity.ResultTypeImage ||
		!strings.HasPrefix(sent[0].InputS3Path, commonservice.JobObjectPath(id, "")) || !strings.HasSuffix(sent[0].InputS3Path, ".jpeg") ||
		!sent[0].InputExisted {
		t.Fatalf("requests = %+v, want one storage request with the image uploaded under the job's prefix", sent)
	}
	if left, reserved := jobObjectsLeft(t, id); len(left) != 0 || reserved != 0 {
		t.Errorf("objects left = %v, reserved = %d; the job's upload must be deleted once the job is done", left, reserved)
	}
	cached, err := testMediaCache.GetMany(context.Background(), []uuid.UUID{memeId})
	if err != nil || cached[memeId].FileId != "img-1" || cached[memeId].Type != entity.ResultTypeImage {
		t.Errorf("file id cache = %+v, %v; want img-1", cached, err)
	}
}

func TestYoutubeJob_DownloadsThenStores(t *testing.T) {
	ctx := context.Background()
	chat, memeId := newChat(), uuid.New()
	ytPath := "youtube/" + uuid.NewString() + ".mp4"
	if _, err := testMinioClient.PutObject(ctx, testTempBucket, ytPath, strings.NewReader("mp4"), 3, minio.PutObjectOptions{}); err != nil {
		t.Fatal(err)
	}
	testServices.Set(chat, scenario{
		youtube: func(sentRequest) *entity.JobResponse {
			return &entity.JobResponse{State: entity.ResponseStateDone, S3Path: ytPath, MimeType: "video/mp4"}
		},
		storage: storedAs(entity.ResponseStateDone, memeId),
	})

	id := submit(t, textMessage(chat, 11, youtubeUrl))
	j := waitFinished(t, id)

	if j.Status != entity.JobStatusDone || j.Source != entity.JobSourceYoutube || j.MediaType != entity.ResultTypeVideo {
		t.Fatalf("job = %s/%s/%s error %q, want a done youtube video", j.Status, j.Source, j.MediaType, j.Error)
	}
	sent := testServices.Sent(chat)
	if len(sent) != 2 || sent[0].Kind != entity.RequestKindYoutube || sent[0].YoutubeUrl != youtubeUrl ||
		sent[1].Kind != entity.RequestKindStorage || sent[1].InputS3Path != ytPath || sent[1].MediaType != entity.ResultTypeVideo {
		t.Fatalf("requests = %+v, want youtube then storage of the download", sent)
	}
	if sent[0].RequestId == sent[1].RequestId {
		t.Error("each request needs its own id")
	}
	// The YouTube download's own text may be skipped here (the fake answers
	// at once); TestJobProgress_TextPerStatus checks it.
	if !objectExists(t, ytPath) {
		t.Error("youtube-service's object must not be deleted by the job")
	}
	if cached, _ := testMediaCache.GetMany(ctx, []uuid.UUID{memeId}); len(cached) != 0 {
		t.Error("a YouTube meme has no Telegram file id to cache")
	}
}

func TestDuplicate_RepliesWithDuplicateStatus_NoCache(t *testing.T) {
	chat, existing := newChat(), uuid.New()
	testDownloader.Put("img-dup", []byte("jpeg"), 0)
	testServices.Set(chat, scenario{storage: storedAs(entity.ResponseStateDuplicate, existing)})

	j := waitFinished(t, submit(t, photoMessage(chat, 12, "img-dup")))

	if j.Status != entity.JobStatusDone || !j.Duplicate || *j.MemeId != existing {
		t.Fatalf("job = %s duplicate %v meme %v, want done duplicate of %s", j.Status, j.Duplicate, j.MemeId, existing)
	}
	waitLastText(t, chat, "STATUS_DUPLICATE of "+existing.String(), func(last string) bool {
		return strings.Contains(last, "STATUS_DUPLICATE") && strings.Contains(last, existing.String())
	})
	if cached, _ := testMediaCache.GetMany(context.Background(), []uuid.UUID{existing}); len(cached) != 0 {
		t.Error("the file id of a duplicate must not be cached for the existing meme")
	}
}

func TestStorageFailed_JobFailsShowsErrorDeletesUpload(t *testing.T) {
	chat := newChat()
	testDownloader.Put("img-bad", []byte("not an image"), 0)
	testServices.Set(chat, scenario{storage: failedWith(entity.ResponseStateFailed, "bad media")})

	id := submit(t, photoMessage(chat, 13, "img-bad"))
	j := waitFinished(t, id)

	if j.Status != entity.JobStatusFailed || j.Error != "saving the meme failed: bad media" {
		t.Fatalf("job = %s %q, want failed with the storage error", j.Status, j.Error)
	}
	waitLastText(t, chat, "the error", func(last string) bool { return last == "❌ saving the meme failed: bad media" })
	if sent := testServices.Sent(chat); len(sent) == 0 || !sent[0].InputExisted {
		t.Fatal("the storage request must have carried the job's upload")
	}
	if left, reserved := jobObjectsLeft(t, id); len(left) != 0 || reserved != 0 {
		t.Errorf("objects left = %v, reserved = %d; the upload of a failed job must be deleted", left, reserved)
	}
	if len(testServices.Sent(chat)) != 1 {
		t.Error("a permanent failure must not be retried")
	}
}

func TestYoutubeCleaned_JobFails(t *testing.T) {
	chat := newChat()
	testServices.Set(chat, scenario{youtube: failedWith(entity.ResponseStateCleaned, "")})

	j := waitFinished(t, submit(t, textMessage(chat, 14, youtubeUrl)))

	if j.Status != entity.JobStatusFailed || !strings.Contains(j.Error, "expired") {
		t.Fatalf("job = %s %q, want failed: expired", j.Status, j.Error)
	}
	if sent := testServices.Sent(chat); len(sent) != 1 {
		t.Errorf("requests = %d, want only the youtube request", len(sent))
	}
}

func TestSameMessageTwice_OneJob(t *testing.T) {
	chat, memeId := newChat(), uuid.New()
	testDownloader.Put("img-twice", []byte("jpeg"), 0)
	testServices.Set(chat, scenario{storage: storedAs(entity.ResponseStateDone, memeId)})
	m := photoMessage(chat, 15, "img-twice")

	id := submit(t, m)
	waitFinished(t, id)
	// Telegram redelivers the webhook.
	if again := submit(t, m); again != id {
		t.Fatalf("job id = %s, want %s", again, id)
	}
	time.Sleep(300 * time.Millisecond)

	if sent := testServices.Sent(chat); len(sent) != 1 {
		t.Errorf("requests = %d, want 1", len(sent))
	}
	if replies := countReplies(testBot.Calls(chat)); replies != 1 {
		t.Errorf("progress messages = %d, want 1", replies)
	}
}

func TestDuplicateResponse_Ignored(t *testing.T) {
	chat, memeId := newChat(), uuid.New()
	testDownloader.Put("img-redeliver", []byte("jpeg"), 0)
	testServices.Set(chat, scenario{storage: storedAs(entity.ResponseStateDone, memeId)})

	waitFinished(t, submit(t, photoMessage(chat, 16, "img-redeliver")))
	calls := len(waitChat(t, chat, "the result", func(last botCall) bool { return strings.Contains(last.Text, memeId.String()) }))

	// Kafka redelivers the result, and a result for some other caller arrives.
	req := testServices.Sent(chat)[0]
	resp := &entity.JobResponse{State: entity.ResponseStateFailed, Error: "late"}
	if err := testEngine.HandleResponse(context.Background(), req.RequestId, resp); err != nil {
		t.Fatal(err)
	}
	if err := testEngine.HandleResponse(context.Background(), uuid.New(), resp); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)

	j, _ := testJobs.Get(context.Background(), service.JobIdOf(chat, 16))
	if j.Status != entity.JobStatusDone || j.Error != "" || len(testBot.Calls(chat)) != calls {
		t.Fatalf("job = %s %q, bot calls %d -> %d; want nothing changed", j.Status, j.Error, calls, len(testBot.Calls(chat)))
	}
}

func TestUnansweredRequest_ResentWithSameId(t *testing.T) {
	chat, memeId := newChat(), uuid.New()
	testDownloader.Put("img-resend", []byte("jpeg"), 0)
	var answered atomic.Int32
	testServices.Set(chat, scenario{storage: func(r sentRequest) *entity.JobResponse {
		if answered.Add(1) < 2 {
			return nil // the first request gets lost
		}
		return &entity.JobResponse{State: entity.ResponseStateDone, MemeId: &memeId}
	}})

	j := waitFinished(t, submit(t, photoMessage(chat, 17, "img-resend")))

	if j.Status != entity.JobStatusDone {
		t.Fatalf("job = %s %q, want done after a re-send", j.Status, j.Error)
	}
	sent := testServices.Sent(chat)
	if len(sent) != 2 || sent[0].RequestId != sent[1].RequestId {
		t.Fatalf("requests = %+v, want the same request sent twice", sent)
	}
}

func TestTransientError_RetriedAndShown(t *testing.T) {
	chat, memeId := newChat(), uuid.New()
	testDownloader.Put("img-flaky", []byte("jpeg"), 1)
	testServices.Set(chat, scenario{storage: storedAs(entity.ResponseStateDone, memeId)})

	j := waitFinished(t, submit(t, photoMessage(chat, 18, "img-flaky")))

	if j.Status != entity.JobStatusDone {
		t.Fatalf("job = %s %q, want done after a retry", j.Status, j.Error)
	}
	want := "⏳ Downloading… (retry 1/2)"
	waitChat(t, chat, "the result", func(last botCall) bool { return strings.Contains(last.Text, memeId.String()) })
	if !slices.Contains(testBot.Texts(chat), want) {
		t.Errorf("texts = %q, want %q", testBot.Texts(chat), want)
	}
}

func TestTransientError_FailsAfterMaxAttempts(t *testing.T) {
	chat := newChat()
	testDownloader.Put("img-broken", []byte("jpeg"), maxAttempts)

	j := waitFinished(t, submit(t, photoMessage(chat, 19, "img-broken")))

	if j.Status != entity.JobStatusFailed || !strings.Contains(j.Error, "connection reset") {
		t.Fatalf("job = %s %q, want failed with the download error", j.Status, j.Error)
	}
	if len(testServices.Sent(chat)) != 0 {
		t.Error("nothing must be sent to storage")
	}
}

func TestEditsFail_JobDoneResultReplied(t *testing.T) {
	chat, memeId := newChat(), uuid.New()
	testBot.FailEdits(chat)
	testDownloader.Put("img-noedit", []byte("jpeg"), 0)
	testServices.Set(chat, scenario{storage: storedAs(entity.ResponseStateDone, memeId)})

	j := waitFinished(t, submit(t, photoMessage(chat, 20, "img-noedit")))

	if j.Status != entity.JobStatusDone {
		t.Fatalf("job = %s %q: a failed edit must not fail the job", j.Status, j.Error)
	}
	waitChat(t, chat, "the result as a new reply", func(last botCall) bool {
		return !last.Edit && last.ReplyTo == 20 && strings.Contains(last.Text, memeText(memeId))
	})
}

func TestOverdueJob_Failed(t *testing.T) {
	chat := newChat()
	testDownloader.Put("img-slow", []byte("jpeg"), 0)
	testServices.Set(chat, scenario{}) // storage never answers

	id := submit(t, photoMessage(chat, 21, "img-slow"))
	waitFor(t, id, "waiting for storage", func(j *entity.Job) bool { return j.Status == entity.JobStatusStoring && j.Waiting })
	if _, err := testDb.Exec(`UPDATE telegram_job SET deadline = now() - interval '1 second' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	j := waitFinished(t, id)

	if j.Status != entity.JobStatusFailed || j.Error != "timed out in storing" || j.RequestId != nil {
		t.Fatalf("job = %s %q request %v, want failed: timed out, request dropped", j.Status, j.Error, j.RequestId)
	}
	waitLastText(t, chat, "the timeout", func(last string) bool { return last == "❌ timed out in storing" })
}

func TestRejectedMessages_NoJob(t *testing.T) {
	chat := newChat()
	forbidden := photoMessage(chat, 22, "img-x")
	forbidden.From.ID = forbiddenUser
	for name, c := range map[string]struct {
		m    func() error
		want string
	}{
		"plain text": {func() error { return testHandler.Submit(context.Background(), textMessage(chat, 23, "hello")) }, "media"},
		"forbidden":  {func() error { return testHandler.Submit(context.Background(), forbidden) }, "not allowed"},
	} {
		t.Run(name, func(t *testing.T) {
			err := c.m()
			var rej *service.RejectedError
			if !errors.As(err, &rej) || !strings.Contains(rej.Reason, c.want) {
				t.Fatalf("err = %v, want rejected: %s", err, c.want)
			}
		})
	}
	for _, msgId := range []int{22, 23} {
		if _, err := testJobs.Get(context.Background(), service.JobIdOf(chat, msgId)); !errors.Is(err, tgstorage.ErrJobNotFound) {
			t.Errorf("message %d: err = %v, want no job", msgId, err)
		}
	}
}

func TestStaleLeaseHolder_WriteRejected(t *testing.T) {
	ctx := context.Background()
	later := time.Now().Add(time.Hour)
	j := &entity.Job{
		Id: uuid.New(), Source: entity.JobSourceTelegramFile, MediaType: entity.ResultTypeImage, Status: entity.JobStatusReplying,
		ChatId: newChat(), MessageId: 1, UserId: 1, RunAfter: later, Deadline: &later,
	}
	if _, created, err := testJobs.Create(ctx, j); err != nil || !created {
		t.Fatalf("create: %v", err)
	}
	stale, err := testJobs.TryLease(ctx, j.Id, "pod-a", -time.Second)
	if err != nil || stale == nil {
		t.Fatalf("lease a: %v", err)
	}
	current, err := testJobs.TryLease(ctx, j.Id, "pod-b", time.Minute)
	if err != nil || current == nil {
		t.Fatalf("lease b after a's lease expired: %v", err)
	}

	stale.Error = "stale write"
	if ok, err := testJobs.Write(ctx, tgstorage.JobWrite{Job: stale, Owner: "pod-a"}); err != nil || ok {
		t.Fatalf("stale write: ok = %v, err = %v; want rejected", ok, err)
	}
	if ok, err := testJobs.Write(ctx, tgstorage.JobWrite{Job: current, Owner: "pod-b", Release: true}); err != nil || !ok {
		t.Fatalf("current write: ok = %v, err = %v", ok, err)
	}
	// An earlier version of the same holder is rejected too.
	if ok, _ := testJobs.Write(ctx, tgstorage.JobWrite{Job: stale, Owner: "pod-b"}); ok {
		t.Fatal("a write of an old version must be rejected")
	}
	got, _ := testJobs.Get(ctx, j.Id)
	if got.Error == "stale write" || got.LockedBy != nil {
		t.Fatalf("job = %q locked by %v", got.Error, got.LockedBy)
	}
}

func countReplies(calls []botCall) int {
	n := 0
	for _, c := range calls {
		if !c.Edit {
			n++
		}
	}
	return n
}
