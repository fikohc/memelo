package app

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/fikohc/memelo/storage-service/conf"
	"github.com/fikohc/memelo/storage-service/storage"
	"github.com/go-playground/validator/v10"
)

// RunMetadataCopy is the metadata-copy command: it copies the meme metadata
// from Elasticsearch (metadata-db.Elastic / Index) to Postgres (postgres.Dsn),
// whatever metadata-db.Backend says. Storage-service must not run meanwhile.
func RunMetadataCopy(cfg *conf.Config) error {
	ctx := context.Background()
	logger := slog.With("service", "MetadataCopy")
	validate := validator.New(validator.WithRequiredStructEnabled())

	if err := storage.RunPostgresMigrations(cfg); err != nil {
		return err
	}
	db, err := storage.NewGormDb(cfg)
	if err != nil {
		return err
	}
	to := storage.NewPostgresMetadataStorage(cfg, db, validate)
	if err := to.Migrate(ctx); err != nil {
		return err
	}
	es, err := storage.NewElasticMetadataStorage(cfg, validate)
	if err != nil {
		return fmt.Errorf("connect to elasticsearch: %w", err)
	}
	from, ok := es.(storage.MetadataSource)
	if !ok {
		return fmt.Errorf("the elasticsearch backend can't be copied from")
	}
	_, err = storage.CopyMetadata(ctx, from, to, logger)
	return err
}
