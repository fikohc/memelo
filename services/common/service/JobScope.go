package service

import (
	"context"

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

type exportKey struct{}

// WithExport marks temp data created with ctx in a job scope as export: an
// object handed to another service, which reads it after this job finished.
// Export objects are deleted at the job's end + TTL (or at once if the job
// failed); all other job objects are internal and deleted when it finishes.
func WithExport(ctx context.Context) context.Context {
	return context.WithValue(ctx, exportKey{}, true)
}

// IsExport reports whether temp data created with ctx is export (WithExport).
func IsExport(ctx context.Context) bool {
	export, _ := ctx.Value(exportKey{}).(bool)
	return export
}

// JobObjectPath is the temp-bucket path of an object owned by a job. All job
// objects share the jobs/ prefix, so a bucket lifecycle rule can back up cleanup.
func JobObjectPath(jobId uuid.UUID, name string) string {
	return "jobs/" + jobId.String() + "/" + name
}
