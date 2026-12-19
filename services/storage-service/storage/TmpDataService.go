package storage

import (
	commonstorage "github.com/fikohc/memelo/common/storage"
	"github.com/fikohc/memelo/storage-service/conf"
)

type TmpDataServiceS3OperationsAdapter commonstorage.S3OperationsAdapter

func NewTmpDataServiceS3Adapter(cfg *conf.Config) (TmpDataServiceS3OperationsAdapter, error) {
	return commonstorage.NewS3OperationsAdapter(cfg.TempStorage)
}
