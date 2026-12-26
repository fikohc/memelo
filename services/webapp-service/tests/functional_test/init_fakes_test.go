package functional_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/fikohc/memelo/webapp/entity"
	"github.com/fikohc/memelo/webapp/service"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"
)

// --- storage-service behind Kafka ---------------------------------------------

// sentRequest is a request a job sent.
type sentRequest struct {
	RequestId   uuid.UUID
	AccountId   uuid.UUID
	Type        entity.JobType
	MediaType   entity.MediaType
	Field       entity.MediaField
	MemeId      *uuid.UUID
	InputS3Path string
	// InputExisted: the upload was in the temp bucket when the request was sent.
	InputExisted bool
}

// responder answers a request; nil withholds the answer.
type responder func(r sentRequest) *entity.JobResponse

// fakeStorage plays storage-service: a request is answered by the responder
// of its upload, through the engine as the Kafka consumer would.
type fakeStorage struct {
	mu         sync.Mutex
	responders map[string]responder
	sent       map[string][]sentRequest
}

func (f *fakeStorage) Set(upload string, r responder) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.responders == nil {
		f.responders = map[string]responder{}
	}
	f.responders[upload] = r
}

func (f *fakeStorage) Sent(upload string) []sentRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]sentRequest(nil), f.sent[upload]...)
}

func (f *fakeStorage) Send(ctx context.Context, j *entity.Job) error {
	r := sentRequest{
		RequestId: *j.RequestId, AccountId: j.AccountId, Type: j.Type, MediaType: j.MediaType, Field: j.Field, MemeId: j.MemeId, InputS3Path: j.InputS3Path,
	}
	_, err := testMinioClient.StatObject(ctx, testTempBucket, r.InputS3Path, minio.StatObjectOptions{})
	r.InputExisted = err == nil

	f.mu.Lock()
	if f.sent == nil {
		f.sent = map[string][]sentRequest{}
	}
	f.sent[j.InputS3Path] = append(f.sent[j.InputS3Path], r)
	answer := f.responders[j.InputS3Path]
	f.mu.Unlock()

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

// --- storage-service's gRPC reads ---------------------------------------------

// fakeProxy serves GetMeme: memes exist unless missing; video memes are the
// ids in videos. The memes belong to testUser; it records the account ids of
// the last GetMeme.
type fakeProxy struct {
	service.StorageProxy
	mu         sync.Mutex
	missing    map[string]bool
	videos     map[string]bool
	lastGetIds []string
}

// LastGetIds are the account ids of the last GetMeme.
func (p *fakeProxy) LastGetIds() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lastGetIds
}

func (p *fakeProxy) AddVideo(id uuid.UUID) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.videos == nil {
		p.videos = map[string]bool{}
	}
	p.videos[id.String()] = true
}

func (p *fakeProxy) Remove(id uuid.UUID) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.missing == nil {
		p.missing = map[string]bool{}
	}
	p.missing[id.String()] = true
}

func (p *fakeProxy) GetMeme(_ context.Context, accountIds []string, id string) (*service.MemeResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lastGetIds = accountIds
	if p.missing[id] {
		return nil, connect.NewError(connect.CodeNotFound, nil)
	}
	typ := "image"
	if p.videos[id] {
		typ = "video"
	}
	return &service.MemeResult{Id: id, Type: typ, Caption: "caption of " + id[:8], AccountId: testUser.AccountId.String()}, nil
}

// --- uploads, tokens, waits -----------------------------------------------------

// upload puts a file in the temp bucket as the browser would and returns its
// path and the token the browser gets for it.
func upload(t *testing.T, mime string) (path, token string) {
	t.Helper()
	ext := ".jpg"
	if strings.HasPrefix(mime, "video/") {
		ext = ".mp4"
	}
	path = "uploads/" + uuid.NewString() + ext
	if _, err := testMinioClient.PutObject(context.Background(), testTempBucket, path, strings.NewReader("bytes"), 5,
		minio.PutObjectOptions{ContentType: mime}); err != nil {
		t.Fatalf("put upload: %v", err)
	}
	return path, tokenFor(t, path, mime)
}

func tokenFor(t *testing.T, path, mime string) string {
	t.Helper()
	tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"s3path": path, "mime": mime, "exp": time.Now().Add(time.Hour).Unix(),
	}).SignedString([]byte(testJwtSecret))
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func parseId(t *testing.T, id string) uuid.UUID {
	t.Helper()
	u, err := uuid.Parse(id)
	if err != nil {
		t.Fatalf("job id %q: %v", id, err)
	}
	return u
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

// waitCleaned waits for the scheduler's cleanup, which runs on its next tick
// after a job finished, and reports whether the job is cleaned, its upload
// is gone and its ledger row is deleted.
func waitCleaned(t *testing.T, id uuid.UUID, path string) (cleaned, uploadLeft bool, state string) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if err := testDb.QueryRow("SELECT cleaned FROM webapp_job WHERE id = $1", id).Scan(&cleaned); err != nil {
			t.Fatalf("read cleaned: %v", err)
		}
		if err := testDb.QueryRow("SELECT state FROM job_object WHERE job_id = $1 AND path = $2", id, path).Scan(&state); err != nil {
			t.Fatalf("read ledger row: %v", err)
		}
		uploadLeft = objectExists(t, path)
		if (cleaned && !uploadLeft && state == "deleted") || time.Now().After(deadline) {
			return cleaned, uploadLeft, state
		}
	}
}
