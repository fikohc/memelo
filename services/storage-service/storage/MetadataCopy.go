package storage

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/google/uuid"
)

// Temporary: copies the meme metadata from Elasticsearch to Postgres once,
// before metadata-db.Backend is switched to postgres. Remove with the
// Elasticsearch backend.

const metadataCopyPageSize = 500

const pgCountByAccountSql = `
SELECT account_id, count(*) AS count FROM meme GROUP BY account_id`

// MetadataSource is what the copy reads: every meme, page by page.
type MetadataSource interface {
	GetAll(ctx context.Context, sortKey entity.ElasticSortKey, pageSize int) ([]*entity.ElasticImageMetaData, entity.ElasticSortKey, error)
}

// CopyMetadata upserts every meme of from into to, keeping each as it is,
// then checks that both hold the same number of memes per account. It can be
// run again: a meme copied before is overwritten.
func CopyMetadata(ctx context.Context, from MetadataSource, to *PostgresMetadataStorageServiceImpl, logger *slog.Logger) error {
	copied := map[uuid.UUID]int64{}
	var key entity.ElasticSortKey
	total := 0
	for {
		page, next, err := from.GetAll(ctx, key, metadataCopyPageSize)
		if err != nil {
			return fmt.Errorf("read memes after %v: %w", key, err)
		}
		for _, m := range page {
			if err := to.Import(ctx, m); err != nil {
				return fmt.Errorf("copy meme %s: %w", m.ImageId, err)
			}
			copied[m.AccountId]++
		}
		total += len(page)
		logger.InfoContext(ctx, "copied memes", "page", len(page), "total", total)
		if len(page) < metadataCopyPageSize || next == nil {
			break
		}
		key = next
	}

	var rows []struct {
		AccountId uuid.UUID `gorm:"column:account_id"`
		Count     int64     `gorm:"column:count"`
	}
	if err := to.db.WithContext(ctx).Raw(pgCountByAccountSql).Scan(&rows).Error; err != nil {
		return fmt.Errorf("count memes in postgres: %w", err)
	}
	inPostgres := map[uuid.UUID]int64{}
	for _, r := range rows {
		inPostgres[r.AccountId] = r.Count
	}
	mismatches := 0
	for account, n := range copied {
		if inPostgres[account] != n {
			mismatches++
			logger.ErrorContext(ctx, "meme count differs", "account", account, "elastic", n, "postgres", inPostgres[account])
		}
	}
	for account, n := range inPostgres {
		if _, ok := copied[account]; !ok {
			mismatches++
			logger.ErrorContext(ctx, "account only in postgres", "account", account, "postgres", n)
		}
	}
	if mismatches > 0 {
		return fmt.Errorf("%d accounts have different meme counts in elasticsearch and postgres", mismatches)
	}
	logger.InfoContext(ctx, "metadata copy done", "memes", total, "accounts", len(copied))
	return nil
}
