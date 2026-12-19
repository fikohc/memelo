package functional_test //nolint

import (
	"context"
	commonservice "github.com/fikohc/memelo/common/service"
	"strings"
	"testing"

	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"
)

func tempObjectExists(t *testing.T, path string) bool {
	t.Helper()
	_, err := testMinioClient.StatObject(context.Background(), testTempBucket, path, minio.StatObjectOptions{})
	return err == nil
}

func putTempObject(t *testing.T) string {
	t.Helper()
	path := "caller/" + uuid.NewString() + ".jpg"
	if _, err := testMinioClient.PutObject(context.Background(), testTempBucket, path, strings.NewReader("x"), 1, minio.PutObjectOptions{}); err != nil {
		t.Fatalf("put: %v", err)
	}
	return path
}

func TestScopedTmpData_OutsideJob_CloseDeletes(t *testing.T) {
	ctx := context.Background()
	tmp := testFfmpeg.tmp

	data, err := tmp.ByBytes(ctx, "image/jpeg", minimalJPEG(2))
	if err != nil {
		t.Fatal(err)
	}
	path, err := data.GetS3Path(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(path, "jobs/") || !tempObjectExists(t, path) {
		t.Fatalf("path = %s, want an uploaded object outside jobs/", path)
	}
	if err := data.Close(); err != nil {
		t.Fatal(err)
	}
	if tempObjectExists(t, path) {
		t.Error("Close outside a job must delete the object")
	}

	internal := putTempObject(t)
	wrapped, err := tmp.WrapInternalS3Path(ctx, internal)
	if err != nil {
		t.Fatal(err)
	}
	_ = wrapped.Close()
	if tempObjectExists(t, internal) {
		t.Error("Close of a wrapped internal object outside a job must delete it")
	}
}

func TestScopedTmpData_InsideJob_RecordedAndKeptOnClose(t *testing.T) {
	j := newHeldJob(t)
	ctx := commonservice.WithJobScope(context.Background(), j.Id)
	tmp := testFfmpeg.tmp

	data, err := tmp.ByBytes(ctx, "image/jpeg", minimalJPEG(2))
	if err != nil {
		t.Fatal(err)
	}
	path, err := data.GetS3Path(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(path, "jobs/"+j.Id.String()+"/") {
		t.Fatalf("path = %s, want it under the job's prefix", path)
	}
	reserved, err := testObjects.ListReserved(ctx, j.Id)
	if err != nil || len(reserved) != 1 || reserved[0].Path != path || reserved[0].Bucket != entity.BucketTemp {
		t.Fatalf("ledger = %+v, %v; want the object reserved for the job", reserved, err)
	}
	_ = data.Close()
	if !tempObjectExists(t, path) {
		t.Error("Close inside a job must keep the object for the job's cleanup")
	}

	internal := putTempObject(t)
	wrapped, err := tmp.WrapInternalS3Path(ctx, internal)
	if err != nil {
		t.Fatal(err)
	}
	_ = wrapped.Close()
	if !tempObjectExists(t, internal) {
		t.Error("Close of a wrapped internal object inside a job must not delete it")
	}
	reserved, err = testObjects.ListReserved(ctx, j.Id)
	if err != nil || len(reserved) != 2 || reserved[1].Path != internal {
		t.Fatalf("ledger = %+v, %v; want the taken-over object reserved for the job", reserved, err)
	}
}
