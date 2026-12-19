package storage

import (
	commonservice "github.com/fikohc/memelo/common/service"
	commonstorage "github.com/fikohc/memelo/common/storage"
)

// NewTmpDataService is the scoped temp-data service: inside a job scope
// (commonservice.WithJobScope) an object a job takes over is recorded in its
// ledger and deleted by its cleanup, not by Close. Outside one (the upload
// URL) it is the common service.
func NewTmpDataService(adapter commonstorage.S3OperationsAdapter, objects JobObjectStorage) (commonservice.TmpDataService, error) {
	return commonservice.NewScopedTmpDataService(adapter, objects)
}
