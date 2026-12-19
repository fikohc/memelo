package service

import (
	"context"
	"fmt"

	"github.com/fikohc/memelo/common/storage"
	"github.com/google/uuid"
)

// CleanJobObjects deletes the temp objects a job owns and marks them deleted
// in its ledger, returning how many it deleted: always its internal objects,
// and its export objects if withExport (they are due). It stops at the first error;
// what is left stays reserved, so a later call retries it. A missing object
// counts as deleted (S3OperationsAdapter.Delete).
func CleanJobObjects(ctx context.Context, store JobObjectStore, ops storage.S3OperationsAdapter, jobId uuid.UUID, withExport bool) (int, error) {
	paths, err := store.ListReserved(ctx, jobId, withExport)
	if err != nil {
		return 0, fmt.Errorf("list objects of job %s: %w", jobId, err)
	}
	for i, path := range paths {
		if err := ops.Delete(ctx, path); err != nil {
			return i, fmt.Errorf("delete %s of job %s: %w", path, jobId, err)
		}
		if err := store.MarkDeleted(ctx, jobId, path); err != nil {
			return i, fmt.Errorf("mark %s of job %s deleted: %w", path, jobId, err)
		}
	}
	return len(paths), nil
}
