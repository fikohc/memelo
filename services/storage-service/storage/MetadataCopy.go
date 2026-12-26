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

// MetadataSource is what the copy reads: every meme with its vectors, page
// by page.
type MetadataSource interface {
	GetAllWithVectors(ctx context.Context, sortKey entity.ElasticSortKey, pageSize int) ([]*entity.ElasticImageMetaData, entity.ElasticSortKey, error)
}

// CopyResult counts what CopyMetadata did.
type CopyResult struct {
	Copied int
	// Skipped are the memes without any embedding vector, not copied.
	Skipped []uuid.UUID
}

// CopyMetadata upserts every meme of from that has an embedding vector into
// to, keeping it as it is; embeddings without a vector are dropped and memes
// without any are skipped. Then it checks that Postgres holds at least the
// copied memes of each account: it may hold more, created there since the
// switch. It can be run again: a meme copied before is overwritten.
func CopyMetadata(ctx context.Context, from MetadataSource, to *PostgresMetadataStorageServiceImpl, logger *slog.Logger) (*CopyResult, error) {
	res := &CopyResult{}
	copied := map[uuid.UUID]int64{}
	var key entity.ElasticSortKey
	for {
		page, next, err := from.GetAllWithVectors(ctx, key, metadataCopyPageSize)
		if err != nil {
			return res, fmt.Errorf("read memes after %v: %w", key, err)
		}
		for _, m := range page {
			m.EmbeddingList = withVectors(m.EmbeddingList)
			if len(m.EmbeddingList) == 0 {
				res.Skipped = append(res.Skipped, m.ImageId)
				logger.WarnContext(ctx, "meme has no embedding vector, not copied", "id", m.ImageId, "account", m.AccountId, "type", m.Type)
				continue
			}
			if err := to.Import(ctx, m); err != nil {
				return res, fmt.Errorf("copy meme %s: %w", m.ImageId, err)
			}
			copied[m.AccountId]++
			res.Copied++
		}
		logger.InfoContext(ctx, "copied memes", "page", len(page), "copied", res.Copied, "skipped", len(res.Skipped))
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
		return res, fmt.Errorf("count memes in postgres: %w", err)
	}
	inPostgres := map[uuid.UUID]int64{}
	for _, r := range rows {
		inPostgres[r.AccountId] = r.Count
	}
	missing := 0
	for account, n := range copied {
		switch pg := inPostgres[account]; {
		case pg < n:
			missing++
			logger.ErrorContext(ctx, "memes missing in postgres", "account", account, "copied", n, "postgres", pg)
		case pg > n:
			logger.InfoContext(ctx, "postgres has more memes than copied (created since the switch)", "account", account, "copied", n, "postgres", pg)
		}
	}
	if missing > 0 {
		return res, fmt.Errorf("%d accounts have fewer memes in postgres than were copied", missing)
	}
	logger.InfoContext(ctx, "metadata copy done", "copied", res.Copied, "skipped", len(res.Skipped), "accounts", len(copied))
	return res, nil
}

// withVectors keeps the embeddings that have a vector.
func withVectors(list []entity.EmbeddingItem) []entity.EmbeddingItem {
	var out []entity.EmbeddingItem
	for _, e := range list {
		if len(e.Data) > 0 {
			out = append(out, e)
		}
	}
	return out
}
