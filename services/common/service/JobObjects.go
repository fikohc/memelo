package service

import (
	"context"

	"github.com/google/uuid"
)

// JobObjectLedger records that a job owns a temp-bucket object. Reserve runs
// before the object is written, so a crash after the upload never leaves an
// object the ledger doesn't know. Reserving a path another job owns fails.
// Each service implements it over its own job_object table. export marks an
// object handed to another service (WithExport). Reserving for a job that is
// already cleaned makes it uncleaned again, so its cleanup deletes the object.
type JobObjectLedger interface {
	Reserve(ctx context.Context, jobId uuid.UUID, path string, export bool) error
}

// JobObjectStore is the ledger as the cleanup needs it.
type JobObjectStore interface {
	// ListReserved returns the temp-bucket paths the job owns that are not
	// deleted yet: the internal ones, and the export ones too if withExport.
	ListReserved(ctx context.Context, jobId uuid.UUID, withExport bool) ([]string, error)
	// MarkDeleted records that the job's object at path is deleted.
	MarkDeleted(ctx context.Context, jobId uuid.UUID, path string) error
}
