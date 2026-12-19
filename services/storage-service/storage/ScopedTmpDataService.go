package storage

import (
	"context"
	"fmt"
	"io"
	"strings"

	commonservice "github.com/fikohc/memelo/common/service"
	commonstorage "github.com/fikohc/memelo/common/storage"
	"github.com/fikohc/memelo/common/temp"
	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/google/uuid"
)

type jobScopeKey struct{}

// WithJobScope makes temp data created with ctx owned by the job: it is
// written under the job's key prefix, recorded in the job's ledger before it
// is uploaded, and deleted by the job's cleanup, never by Close.
func WithJobScope(ctx context.Context, jobId uuid.UUID) context.Context {
	return context.WithValue(ctx, jobScopeKey{}, jobId)
}

// JobScope returns the job owning temp data created with ctx, if any.
func JobScope(ctx context.Context) (uuid.UUID, bool) {
	id, ok := ctx.Value(jobScopeKey{}).(uuid.UUID)
	return id, ok
}

// JobObjectPath is the temp-bucket path of an object owned by a job. All job
// objects share the jobs/ prefix, so a bucket lifecycle rule can back up cleanup.
func JobObjectPath(jobId uuid.UUID, name string) string {
	return "jobs/" + jobId.String() + "/" + name
}

// scopedTmpDataService is the TmpDataService of storage-service. Outside a
// job scope it is the plain temp-data service; inside one (WithJobScope) the
// data it creates or wraps is owned by the job, see WithJobScope.
type scopedTmpDataService struct {
	commonservice.TmpDataService

	ops    commonstorage.S3OperationsAdapter
	ledger JobStorage
}

// NewScopedTmpDataService is the TmpDataService every storage-service user
// gets, so pipeline steps that close their data are safe inside a job.
func NewScopedTmpDataService(adapter TmpDataServiceS3OperationsAdapter, ledger JobStorage) (commonservice.TmpDataService, error) {
	base, err := commonservice.NewTmpDataS3Service(adapter)
	if err != nil {
		return nil, err
	}
	return &scopedTmpDataService{TmpDataService: base, ops: adapter, ledger: ledger}, nil
}

func (s *scopedTmpDataService) ByBytes(ctx context.Context, mime string, data []byte) (temp.S3BackedData, error) {
	return s.WrapData(ctx, mime, temp.DataBytes(data))
}

func (s *scopedTmpDataService) ByReader(ctx context.Context, mime string, reader io.Reader) (temp.S3BackedData, error) {
	if _, ok := JobScope(ctx); !ok {
		return s.TmpDataService.ByReader(ctx, mime, reader)
	}
	data, err := temp.DataTemp(reader)
	if err != nil {
		return nil, err
	}
	return s.WrapData(ctx, mime, data)
}

func (s *scopedTmpDataService) ByReaderUpload(ctx context.Context, mime string, reader io.Reader) (temp.S3BackedData, error) {
	jobId, ok := JobScope(ctx)
	if !ok {
		return s.TmpDataService.ByReaderUpload(ctx, mime, reader)
	}
	path := JobObjectPath(jobId, newObjectName(mime))
	if err := s.uploadAt(ctx, jobId, path, mime, temp.DataStream(reader)); err != nil {
		return nil, err
	}
	return s.wrapOwned(path), nil
}

func (s *scopedTmpDataService) WrapData(ctx context.Context, mime string, data temp.Data) (temp.S3BackedData, error) {
	jobId, ok := JobScope(ctx)
	if !ok {
		return s.TmpDataService.WrapData(ctx, mime, data)
	}
	return temp.NewS3BackedDataFromLocal(
		data,
		s.ops.IsGs(),
		func(ctx context.Context, d temp.Data) (string, error) {
			path := JobObjectPath(jobId, newObjectName(mime))
			if err := s.uploadAt(ctx, jobId, path, mime, d); err != nil {
				return "", err
			}
			return path, nil
		},
		s.ops.GetUrl,
		s.ops.GetPresignedUrl,
		noDelete,
	), nil
}

// WrapInternalS3Path wraps a temp object; inside a job scope Close never
// deletes it, as the object may be read by a later state or another service.
func (s *scopedTmpDataService) WrapInternalS3Path(ctx context.Context, path string) (temp.S3BackedData, error) {
	if _, ok := JobScope(ctx); !ok {
		return s.TmpDataService.WrapInternalS3Path(ctx, path)
	}
	return s.wrapOwned(path), nil
}

// uploadAt reserves path for the job and uploads data to it.
func (s *scopedTmpDataService) uploadAt(ctx context.Context, jobId uuid.UUID, path string, mime string, data temp.Data) error {
	// Reserve first: a crash after the upload must not leave an object the
	// ledger doesn't know about.
	if err := s.ledger.Reserve(ctx, jobId, entity.BucketTemp, path); err != nil {
		return err
	}
	if err := s.ops.Save(ctx, path, data, commonstorage.WithContentType(mime)); err != nil {
		return fmt.Errorf("upload %s failed: %w", path, err)
	}
	return nil
}

// wrapOwned wraps an object of a job scope; Close never deletes it: the job's
// cleanup deletes the objects in its ledger.
func (s *scopedTmpDataService) wrapOwned(path string) temp.S3BackedData {
	return temp.NewS3BackedDataFromPath(path, s.ops.IsGs(), s.ops.Read, s.ops.GetUrl, s.ops.GetPresignedUrl, noDelete)
}

func noDelete(context.Context, string) error { return nil }

func newObjectName(mime string) string {
	ext := "bin"
	if _, sub, ok := strings.Cut(mime, "/"); ok && sub != "" && sub != "octet-stream" {
		ext = sub
	}
	return uuid.NewString() + "." + ext
}

// ObjectDeleter deletes job-owned objects during cleanup.
type ObjectDeleter interface {
	Delete(ctx context.Context, bucket entity.ObjectBucket, path string) error
}

type objectDeleter struct {
	temp  commonstorage.S3OperationsAdapter
	media commonstorage.S3OperationsAdapter
}

func NewObjectDeleter(tempOps TmpDataServiceS3OperationsAdapter, mediaOps MediaStorageServiceS3Adapter) ObjectDeleter {
	return &objectDeleter{temp: tempOps, media: mediaOps}
}

func (d *objectDeleter) Delete(ctx context.Context, bucket entity.ObjectBucket, path string) error {
	switch bucket {
	case entity.BucketTemp:
		return d.temp.Delete(ctx, path)
	case entity.BucketMedia:
		return d.media.Delete(ctx, path)
	default:
		return fmt.Errorf("unknown bucket %q", bucket)
	}
}
