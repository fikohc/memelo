package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/fikohc/memelo/common/storage"
	"github.com/fikohc/memelo/common/temp"
	"github.com/google/uuid"
)

// fakeS3 keeps objects in memory and can fail deletes of one path.
type fakeS3 struct {
	mu        sync.Mutex
	objects   map[string][]byte
	failPath  string
	deleteErr error
}

func newFakeS3() *fakeS3 { return &fakeS3{objects: map[string][]byte{}} }

func (f *fakeS3) Save(_ context.Context, path string, data temp.Data, _ ...storage.SaveOptions) error {
	r, err := data.Reader()
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.objects[path] = b
	return nil
}

func (f *fakeS3) Read(_ context.Context, path string) (temp.Data, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.objects[path]
	if !ok {
		return nil, errors.New("no such key")
	}
	return temp.DataBytes(b), nil
}

func (f *fakeS3) GetUrl(_ context.Context, path string) (string, error) { return "url/" + path, nil }
func (f *fakeS3) GetPresignedUrl(_ context.Context, path string) (string, error) {
	return "presigned/" + path, nil
}
func (f *fakeS3) GetPresignedPostUrl(context.Context, string, string, int64) (storage.PresignedPostData, error) {
	return storage.PresignedPostData{}, nil
}
func (f *fakeS3) IsGs() bool { return false }

func (f *fakeS3) Delete(_ context.Context, path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if path == f.failPath {
		return f.deleteErr
	}
	delete(f.objects, path)
	return nil
}

func (f *fakeS3) put(path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.objects[path] = []byte("x")
}

func (f *fakeS3) has(path string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.objects[path]
	return ok
}

// memLedger is an in-memory job_object table: path -> owner and state.
type memLedger struct {
	mu      sync.Mutex
	owner   map[string]uuid.UUID
	deleted map[string]bool
	export  map[string]bool
	order   []string
}

func newMemLedger() *memLedger {
	return &memLedger{owner: map[string]uuid.UUID{}, deleted: map[string]bool{}, export: map[string]bool{}}
}

func (l *memLedger) Reserve(_ context.Context, jobId uuid.UUID, path string, export bool) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if o, ok := l.owner[path]; ok {
		if o != jobId {
			return errors.New("path owned by another job")
		}
		return nil
	}
	l.owner[path] = jobId
	l.export[path] = export
	l.order = append(l.order, path)
	return nil
}

func (l *memLedger) ListReserved(_ context.Context, jobId uuid.UUID, withExport bool) ([]string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, p := range l.order {
		if l.owner[p] == jobId && !l.deleted[p] && (withExport || !l.export[p]) {
			out = append(out, p)
		}
	}
	return out, nil
}

func (l *memLedger) MarkDeleted(_ context.Context, jobId uuid.UUID, path string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.owner[path] == jobId {
		l.deleted[path] = true
	}
	return nil
}

func (l *memLedger) reservedBy(path string) (uuid.UUID, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	o, ok := l.owner[path]
	return o, ok
}

func newScoped(t *testing.T) (TmpDataService, *fakeS3, *memLedger) {
	t.Helper()
	s3, ledger := newFakeS3(), newMemLedger()
	tmp, err := NewScopedTmpDataService(s3, ledger)
	if err != nil {
		t.Fatal(err)
	}
	return tmp, s3, ledger
}

func uploadedPath(t *testing.T, ctx context.Context, d temp.S3BackedData) string {
	t.Helper()
	path, err := d.GetS3Path(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func TestScoped_OutsideJob_LikeCommonService(t *testing.T) {
	ctx := context.Background()
	tmp, s3, ledger := newScoped(t)

	data, err := tmp.ByBytes(ctx, "image/jpeg", []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	path := uploadedPath(t, ctx, data)
	if strings.HasPrefix(path, "jobs/") || !s3.has(path) {
		t.Fatalf("path = %s, want an uploaded object outside jobs/", path)
	}
	if _, ok := ledger.reservedBy(path); ok {
		t.Error("an object outside a job must not be in the ledger")
	}
	_ = data.Close()
	if s3.has(path) {
		t.Error("Close outside a job must delete the object")
	}

	s3.objects["caller/a.jpg"] = []byte("x")
	wrapped, err := tmp.WrapInternalS3Path(ctx, "caller/a.jpg")
	if err != nil {
		t.Fatal(err)
	}
	_ = wrapped.Close()
	if s3.has("caller/a.jpg") {
		t.Error("Close of a wrapped internal object outside a job must delete it")
	}
}

func TestScoped_InsideJob_CreatedDataReservedAndKeptOnClose(t *testing.T) {
	jobId := uuid.New()
	ctx := WithJobScope(context.Background(), jobId)
	tmp, s3, ledger := newScoped(t)

	created := map[string]func() (temp.S3BackedData, error){
		"ByBytes":  func() (temp.S3BackedData, error) { return tmp.ByBytes(ctx, "image/jpeg", []byte("a")) },
		"ByReader": func() (temp.S3BackedData, error) { return tmp.ByReader(ctx, "image/jpeg", strings.NewReader("b")) },
		"ByReaderUpload": func() (temp.S3BackedData, error) {
			return tmp.ByReaderUpload(ctx, "video/mp4", bytes.NewReader([]byte("c")))
		},
		"WrapData": func() (temp.S3BackedData, error) { return tmp.WrapData(ctx, "image/png", temp.DataBytes([]byte("d"))) },
	}
	for name, create := range created {
		t.Run(name, func(t *testing.T) {
			data, err := create()
			if err != nil {
				t.Fatal(err)
			}
			path := uploadedPath(t, ctx, data)
			if !strings.HasPrefix(path, JobObjectPath(jobId, "")) {
				t.Fatalf("path = %s, want it under the job's prefix", path)
			}
			if owner, ok := ledger.reservedBy(path); !ok || owner != jobId {
				t.Fatalf("ledger owner of %s = %v, %v; want the job", path, owner, ok)
			}
			_ = data.Close()
			if !s3.has(path) {
				t.Error("Close inside a job must keep the object for the job's cleanup")
			}
		})
	}
}

func TestScoped_InsideJob_WrapInternal_TakenOverByJob(t *testing.T) {
	jobId := uuid.New()
	ctx := WithJobScope(context.Background(), jobId)
	tmp, s3, ledger := newScoped(t)
	s3.objects["upload/a.jpg"] = []byte("x")

	wrapped, err := tmp.WrapInternalS3Path(ctx, "upload/a.jpg")
	if err != nil {
		t.Fatal(err)
	}
	_ = wrapped.Close()
	if !s3.has("upload/a.jpg") {
		t.Error("Close inside a job must not delete a taken-over object")
	}
	if owner, ok := ledger.reservedBy("upload/a.jpg"); !ok || owner != jobId {
		t.Fatalf("ledger owner = %v, %v; want the job, so its cleanup deletes the object", owner, ok)
	}
	if n, err := CleanJobObjects(context.Background(), ledger, s3, jobId, true); err != nil || n != 1 || s3.has("upload/a.jpg") {
		t.Errorf("cleanup: n = %d, err = %v, still there = %v; want it deleted", n, err, s3.has("upload/a.jpg"))
	}
}

func TestScoped_InsideJob_PathOfAnotherJob_Rejected(t *testing.T) {
	tmp, s3, ledger := newScoped(t)
	s3.objects["shared.jpg"] = []byte("x")
	if err := ledger.Reserve(context.Background(), uuid.New(), "shared.jpg", false); err != nil {
		t.Fatal(err)
	}
	if _, err := tmp.WrapInternalS3Path(WithJobScope(context.Background(), uuid.New()), "shared.jpg"); err == nil {
		t.Fatal("taking over another job's object must fail")
	}
}

func TestScoped_InsideJob_ExternalNeverOwned(t *testing.T) {
	ctx := WithJobScope(context.Background(), uuid.New())
	tmp, s3, ledger := newScoped(t)
	s3.objects["caller/in.jpg"] = []byte("x")

	in, err := tmp.WrapExternalS3Path(ctx, "caller/in.jpg")
	if err != nil {
		t.Fatal(err)
	}
	_ = in.Close()
	if !s3.has("caller/in.jpg") {
		t.Error("an external object must never be deleted")
	}
	if _, ok := ledger.reservedBy("caller/in.jpg"); ok {
		t.Error("an external object must not be in the job's ledger")
	}
}

func TestCleanJobObjects_DeletesAndMarksOnlyTheJobsObjects(t *testing.T) {
	ctx := context.Background()
	s3, ledger := newFakeS3(), newMemLedger()
	job, other := uuid.New(), uuid.New()
	for _, p := range []string{"a", "b"} {
		s3.objects[p] = []byte("x")
		_ = ledger.Reserve(ctx, job, p, false)
	}
	s3.objects["c"] = []byte("x")
	_ = ledger.Reserve(ctx, other, "c", false)

	n, err := CleanJobObjects(ctx, ledger, s3, job, true)
	if err != nil || n != 2 {
		t.Fatalf("n = %d, err = %v; want 2 deleted", n, err)
	}
	if s3.has("a") || s3.has("b") || !s3.has("c") {
		t.Errorf("objects left: a=%v b=%v c=%v; want only the other job's c", s3.has("a"), s3.has("b"), s3.has("c"))
	}
	if left, _ := ledger.ListReserved(ctx, job, true); len(left) != 0 {
		t.Errorf("still reserved: %v", left)
	}
	if n, err := CleanJobObjects(ctx, ledger, s3, job, true); err != nil || n != 0 {
		t.Errorf("second clean: n = %d, err = %v; want nothing to do", n, err)
	}
}

func TestCleanJobObjects_StopsOnError_RestStaysReserved(t *testing.T) {
	ctx := context.Background()
	s3, ledger := newFakeS3(), newMemLedger()
	job := uuid.New()
	for _, p := range []string{"a", "b", "c"} {
		s3.objects[p] = []byte("x")
		_ = ledger.Reserve(ctx, job, p, false)
	}
	s3.failPath, s3.deleteErr = "b", errors.New("s3 down")

	n, err := CleanJobObjects(ctx, ledger, s3, job, true)
	if err == nil || n != 1 {
		t.Fatalf("n = %d, err = %v; want 1 deleted and the error", n, err)
	}
	if left, _ := ledger.ListReserved(ctx, job, true); len(left) != 2 || left[0] != "b" || left[1] != "c" {
		t.Errorf("reserved = %v; want b and c kept for the retry", left)
	}

	s3.failPath = ""
	if n, err := CleanJobObjects(ctx, ledger, s3, job, true); err != nil || n != 2 {
		t.Errorf("retry: n = %d, err = %v; want the rest deleted", n, err)
	}
}

func TestScoped_Export_ReservedAsExport(t *testing.T) {
	tmp, _, ledger := newScoped(t)
	jobId := uuid.New()
	ctx := WithJobScope(context.Background(), jobId)

	internal, err := tmp.ByBytes(ctx, "image/jpeg", []byte("a"))
	if err != nil {
		t.Fatal(err)
	}
	export, err := tmp.ByBytes(WithExport(ctx), "image/jpeg", []byte("b"))
	if err != nil {
		t.Fatal(err)
	}
	ip, _ := internal.GetS3Path(ctx)
	ep, _ := export.GetS3Path(ctx)
	if ledger.export[ip] || !ledger.export[ep] {
		t.Fatalf("export flags = internal %v, export %v; want false, true", ledger.export[ip], ledger.export[ep])
	}
}

func TestCleanJobObjects_ExportOnlyWhenDue_InternalAlways(t *testing.T) {
	ctx := context.Background()
	s3, ledger := newFakeS3(), newMemLedger()
	job := uuid.New()
	for _, p := range []string{"in", "out"} {
		s3.put(p)
	}
	_ = ledger.Reserve(ctx, job, "in", false)
	_ = ledger.Reserve(ctx, job, "out", true)

	if n, err := CleanJobObjects(ctx, ledger, s3, job, false); err != nil || n != 1 || s3.has("in") || !s3.has("out") {
		t.Fatalf("not due: n=%d err=%v; want only the internal object deleted", n, err)
	}
	// An internal object found later (e.g. from a late run) goes with any pass.
	s3.put("late")
	_ = ledger.Reserve(ctx, job, "late", false)
	if n, err := CleanJobObjects(ctx, ledger, s3, job, true); err != nil || n != 2 || s3.has("out") || s3.has("late") {
		t.Fatalf("due: n=%d err=%v; want the export and the late internal object deleted", n, err)
	}
}
