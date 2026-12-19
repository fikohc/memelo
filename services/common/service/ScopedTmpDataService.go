package service

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/fikohc/memelo/common/storage"
	"github.com/fikohc/memelo/common/temp"
	"github.com/google/uuid"
)

// scopedTmpDataService is the TmpDataService of a service with jobs. Outside a
// job scope it is the plain temp-data service; inside one (WithJobScope) the
// data it creates or takes over is owned by the job:
//   - written under JobObjectPath,
//   - reserved in the ledger before it is uploaded,
//   - never deleted by Close: the job's cleanup (CleanJobObjects) deletes it.
//
// Pipeline code that closes what it creates is then safe inside a job: the
// objects outlive the call that made them, for later states or other services.
type scopedTmpDataService struct {
	TmpDataService

	ops    storage.S3OperationsAdapter
	ledger JobObjectLedger
}

// NewScopedTmpDataService wraps the common temp-data service over ops with
// job ownership recorded in ledger.
func NewScopedTmpDataService(ops storage.S3OperationsAdapter, ledger JobObjectLedger) (TmpDataService, error) {
	base, err := NewTmpDataS3Service(ops)
	if err != nil {
		return nil, err
	}
	return &scopedTmpDataService{TmpDataService: base, ops: ops, ledger: ledger}, nil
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
	if err := s.uploadAt(ctx, jobId, path, IsExport(ctx), mime, temp.DataStream(reader)); err != nil {
		return nil, err
	}
	return s.wrapJobObject(path), nil
}

func (s *scopedTmpDataService) WrapData(ctx context.Context, mime string, data temp.Data) (temp.S3BackedData, error) {
	jobId, ok := JobScope(ctx)
	if !ok {
		return s.TmpDataService.WrapData(ctx, mime, data)
	}
	// The upload is lazy and runs with a later caller's context: take the
	// export mark from the context the data is created with.
	export := IsExport(ctx)
	return temp.NewS3BackedDataFromLocal(
		data,
		s.ops.IsGs(),
		func(ctx context.Context, d temp.Data) (string, error) {
			path := JobObjectPath(jobId, newObjectName(mime))
			if err := s.uploadAt(ctx, jobId, path, export, mime, d); err != nil {
				return "", err
			}
			return path, nil
		},
		s.ops.GetUrl,
		s.ops.GetPresignedUrl,
		noDelete,
	), nil
}

// WrapInternalS3Path takes over an existing temp object. Inside a job scope
// it becomes the job's: reserved in the ledger, deleted by the job's cleanup,
// not by Close.
func (s *scopedTmpDataService) WrapInternalS3Path(ctx context.Context, path string) (temp.S3BackedData, error) {
	jobId, ok := JobScope(ctx)
	if !ok {
		return s.TmpDataService.WrapInternalS3Path(ctx, path)
	}
	if err := s.ledger.Reserve(ctx, jobId, path, IsExport(ctx)); err != nil {
		return nil, err
	}
	return s.wrapJobObject(path), nil
}

// uploadAt reserves path for the job and uploads data to it.
func (s *scopedTmpDataService) uploadAt(ctx context.Context, jobId uuid.UUID, path string, export bool, mime string, data temp.Data) error {
	// Reserve first: a crash after the upload must not leave an object the
	// ledger doesn't know about.
	if err := s.ledger.Reserve(ctx, jobId, path, export); err != nil {
		return err
	}
	if err := s.ops.Save(ctx, path, data, storage.WithContentType(mime)); err != nil {
		return fmt.Errorf("upload %s failed: %w", path, err)
	}
	return nil
}

// wrapJobObject wraps an object a job owns; Close never deletes it, the job's
// cleanup does.
func (s *scopedTmpDataService) wrapJobObject(path string) temp.S3BackedData {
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
