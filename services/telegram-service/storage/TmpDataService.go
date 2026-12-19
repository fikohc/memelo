package storage

import (
	commonservice "github.com/fikohc/memelo/common/service"
	commonstorage "github.com/fikohc/memelo/common/storage"
	"github.com/fikohc/memelo/telegram-service/conf"
)

type TmpDataServiceS3OperationsAdapter commonstorage.S3OperationsAdapter

func NewTmpDataServiceS3Adapter(cfg *conf.Config) (TmpDataServiceS3OperationsAdapter, error) {
	return commonstorage.NewS3OperationsAdapter(cfg.TempStorage)
}

// NewTmpDataService is the scoped temp-data service: inside a job scope
// (commonservice.WithJobScope) the upload a job makes is recorded in its
// ledger and deleted by its cleanup, not by Close.
func NewTmpDataService(adapter TmpDataServiceS3OperationsAdapter, objects JobObjectStorage) (commonservice.TmpDataService, error) {
	return commonservice.NewScopedTmpDataService(adapter, objects)
}
