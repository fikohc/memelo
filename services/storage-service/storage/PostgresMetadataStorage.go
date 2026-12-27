package storage

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand"
	"strconv"
	"strings"
	"time"

	"github.com/fikohc/memelo/storage-service/conf"
	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/go-playground/validator/v10"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Postgres (ParadeDB) backend of MetadataStorageService: the meme table, its
// embeddings in meme_embedding (pgvector), BM25 text search with pg_search.
//
// Every query is one complete literal; the column list is repeated in each.
// The fuzzy distance (1, transpositions cost 1) and the tag boost (2) are
// constants in the SQL: pg_search takes them as type modifiers, which cannot
// be query parameters. search.Fuzziness and search.TagBoost apply only to the
// Elasticsearch backend.

// pgKnnCandidates is the number of nearest embedding rows read before they are
// grouped by meme, as Elasticsearch's num_candidates.
const pgKnnCandidates = 1000

// rrfConstant is the k of reciprocal rank fusion: score = Σ 1/(k + rank).
const rrfConstant = 60

const pgSetKnnScanSql = `
SET LOCAL hnsw.iterative_scan = relaxed_order`

const pgSetKnnEfSearchSql = `
SET LOCAL hnsw.ef_search = 1000`

const pgEmbeddingDimensionsSql = `
SELECT atttypmod FROM pg_attribute
WHERE attrelid = 'meme_embedding'::regclass AND attname = 'embedding'`

const pgUpsertMemeSql = `
INSERT INTO meme (image_id, s3_id, account_id, type, hash, result, result_data, result_per_video_slices,
                  thumb_size, image_size, tags, edited, tags_edited, created, updated)
VALUES (@image_id, @s3_id, @account_id, @type, @hash, @result, CAST(@result_data AS jsonb), CAST(@result_per_video_slices AS jsonb),
        CAST(@thumb_size AS jsonb), CAST(@image_size AS jsonb), CAST(@tags AS text[]), @edited, @tags_edited, @created, @updated)
ON CONFLICT (image_id) DO UPDATE SET
    s3_id = EXCLUDED.s3_id, account_id = EXCLUDED.account_id, type = EXCLUDED.type, hash = EXCLUDED.hash,
    result = EXCLUDED.result, result_data = EXCLUDED.result_data,
    result_per_video_slices = EXCLUDED.result_per_video_slices, thumb_size = EXCLUDED.thumb_size,
    image_size = EXCLUDED.image_size, tags = EXCLUDED.tags, edited = EXCLUDED.edited,
    tags_edited = EXCLUDED.tags_edited, created = EXCLUDED.created, updated = EXCLUDED.updated,
    version = meme.version + 1
RETURNING version`

const pgUpdateMemeIfUnchangedSql = `
UPDATE meme SET
    s3_id = @s3_id, account_id = @account_id, type = @type, hash = @hash, result = @result,
    result_data = CAST(@result_data AS jsonb), result_per_video_slices = CAST(@result_per_video_slices AS jsonb),
    thumb_size = CAST(@thumb_size AS jsonb), image_size = CAST(@image_size AS jsonb), tags = CAST(@tags AS text[]), edited = @edited,
    tags_edited = @tags_edited, created = @created, updated = @updated, version = version + 1
WHERE image_id = @image_id AND version = @version
RETURNING version`

const pgDeleteEmbeddingsSql = `
DELETE FROM meme_embedding WHERE image_id = @image_id`

const pgInsertEmbeddingsSql = `
INSERT INTO meme_embedding (image_id, account_id, ord, model, type, time_start, time_end, embedding)
SELECT @image_id, @account_id, e.ord, e.value->>'Model', e.value->>'Type',
       (e.value->>'TimeStart')::integer, (e.value->>'TimeEnd')::integer, (e.value->'Data')::text::vector
FROM jsonb_array_elements(CAST(@embeddings AS jsonb)) WITH ORDINALITY AS e(value, ord)`

const pgGetByIdSql = `
SELECT m.image_id, m.s3_id, m.account_id, m.type, m.hash, m.result, m.result_data, m.result_per_video_slices,
       m.thumb_size, m.image_size, array_to_json(m.tags) AS tags, m.edited, m.tags_edited, m.created, m.updated,
       m.version,
       (SELECT json_agg(json_build_object('Data', e.embedding::real[], 'Model', e.model, 'Type', e.type,
                                          'TimeStart', e.time_start, 'TimeEnd', e.time_end) ORDER BY e.ord)
        FROM meme_embedding e WHERE e.image_id = m.image_id) AS embedding_list
FROM meme m
WHERE m.image_id = @id AND m.account_id = ANY(CAST(@accounts AS uuid[]))`

const pgGetAllSql = `
SELECT m.image_id, m.s3_id, m.account_id, m.type, m.hash, m.result, m.result_data, m.result_per_video_slices,
       m.thumb_size, m.image_size, array_to_json(m.tags) AS tags, m.edited, m.tags_edited, m.created, m.updated,
       m.version,
       (SELECT json_agg(json_build_object('Data', e.embedding::real[], 'Model', e.model, 'Type', e.type,
                                          'TimeStart', e.time_start, 'TimeEnd', e.time_end) ORDER BY e.ord)
        FROM meme_embedding e WHERE e.image_id = m.image_id) AS embedding_list
FROM meme m
WHERE (CAST(@after AS uuid) IS NULL OR m.image_id > CAST(@after AS uuid))
ORDER BY m.image_id
LIMIT @limit`

const pgListSql = `
SELECT m.image_id, m.s3_id, m.account_id, m.type, m.hash, m.result, m.result_data, m.result_per_video_slices,
       m.thumb_size, m.image_size, array_to_json(m.tags) AS tags, m.edited, m.tags_edited, m.created, m.updated,
       m.version,
       (SELECT json_agg(json_build_object('Data', e.embedding::real[], 'Model', e.model, 'Type', e.type,
                                          'TimeStart', e.time_start, 'TimeEnd', e.time_end) ORDER BY e.ord)
        FROM meme_embedding e WHERE e.image_id = m.image_id) AS embedding_list
FROM meme m
WHERE (CAST(@type AS text) IS NULL OR m.type = CAST(@type AS text))
  AND (CAST(@account AS uuid) IS NULL OR m.account_id = CAST(@account AS uuid))
  AND (NOT CAST(@untagged AS boolean) OR cardinality(m.tags) = 0)
  AND (CAST(@after AS uuid) IS NULL OR m.image_id > CAST(@after AS uuid))
ORDER BY m.image_id
LIMIT @limit`

const pgByAccountOrderByCreatedSql = `
SELECT m.image_id, m.s3_id, m.account_id, m.type, m.hash, m.result, m.result_data, m.result_per_video_slices,
       m.thumb_size, m.image_size, array_to_json(m.tags) AS tags, m.edited, m.tags_edited, m.created, m.updated,
       m.version,
       (SELECT json_agg(json_build_object('Data', e.embedding::real[], 'Model', e.model, 'Type', e.type,
                                          'TimeStart', e.time_start, 'TimeEnd', e.time_end) ORDER BY e.ord)
        FROM meme_embedding e WHERE e.image_id = m.image_id) AS embedding_list
FROM meme m
WHERE m.account_id = ANY(CAST(@accounts AS uuid[]))
  AND (CAST(@type AS text) IS NULL OR m.type = CAST(@type AS text))
  AND m.tags @> CAST(@tags AS text[])
  AND (CAST(@after_created AS bigint) IS NULL OR (m.created, m.image_id) < (CAST(@after_created AS bigint), CAST(@after_id AS uuid)))
ORDER BY m.created DESC, m.image_id DESC
LIMIT @limit`

const pgDuplicatesByHashSql = `
SELECT m.image_id, m.s3_id, m.account_id, m.type, m.hash, m.result, m.result_data, m.result_per_video_slices,
       m.thumb_size, m.image_size, array_to_json(m.tags) AS tags, m.edited, m.tags_edited, m.created, m.updated,
       m.version,
       (SELECT json_agg(json_build_object('Data', e.embedding::real[], 'Model', e.model, 'Type', e.type,
                                          'TimeStart', e.time_start, 'TimeEnd', e.time_end) ORDER BY e.ord)
        FROM meme_embedding e WHERE e.image_id = m.image_id) AS embedding_list
FROM meme m
WHERE m.account_id = ANY(CAST(@accounts AS uuid[]))
  AND m.hash = @hash
  AND NOT (m.image_id = ANY(CAST(@exclude AS uuid[])))
  AND (CAST(@after AS uuid) IS NULL OR m.image_id < CAST(@after AS uuid))
ORDER BY m.image_id DESC
LIMIT @limit`

// The score is on Elasticsearch's cosine scale, (1 + cos) / 2, and is the
// best over the meme's embeddings (nested kNN), so the duplicate thresholds
// of the config keep their meaning. Only memes of @type are candidates; the
// type is filtered in the scan, so the other type's embeddings don't take
// candidate slots.
const pgDuplicatesByEmbeddingSql = `
WITH nearest AS (
    SELECT e.image_id, e.embedding <=> CAST(@q AS vector) AS distance
    FROM meme_embedding e
    JOIN meme m ON m.image_id = e.image_id
    WHERE e.account_id = ANY(CAST(@accounts AS uuid[])) AND NOT (e.image_id = ANY(CAST(@exclude AS uuid[])))
      AND m.type = @type
    ORDER BY e.embedding <=> CAST(@q AS vector)
    LIMIT @candidates
), best AS (
    SELECT n.image_id, (2 - min(n.distance)) / 2 AS score
    FROM nearest n
    GROUP BY n.image_id
    ORDER BY score DESC, n.image_id
    LIMIT @k
)
SELECT m.image_id, m.s3_id, m.account_id, m.type, m.hash, m.result, m.result_data, m.result_per_video_slices,
       m.thumb_size, m.image_size, array_to_json(m.tags) AS tags, m.edited, m.tags_edited, m.created, m.updated,
       m.version,
       (SELECT json_agg(json_build_object('Data', e.embedding::real[], 'Model', e.model, 'Type', e.type,
                                          'TimeStart', e.time_start, 'TimeEnd', e.time_end) ORDER BY e.ord)
        FROM meme_embedding e WHERE e.image_id = m.image_id) AS embedding_list,
       b.score
FROM best b
JOIN meme m ON m.image_id = b.image_id
WHERE b.score >= @threshold AND (CAST(@after AS uuid) IS NULL OR m.image_id > CAST(@after AS uuid))
ORDER BY m.image_id`

// Reciprocal rank fusion of a BM25 list (all words of the query in the text,
// fuzzy, or any word in the tags, boosted) and a kNN list (best embedding of
// each meme); a meme in either list is a hit. Both lists take the filters.
const pgHybridSearchSql = `
WITH bm25 AS (
    SELECT s.image_id, row_number() OVER (ORDER BY s.score DESC, s.image_id) AS rank
    FROM (
        SELECT m.image_id, pdb.score(m.image_id) AS score
        FROM meme m
        WHERE (m.result &&& CAST(@query AS text)::pdb.fuzzy(1, f, t)
               OR m.tags ||| CAST(@query AS text)::pdb.fuzzy(1, f, t)::pdb.boost(2))
          AND m.account_id = ANY(CAST(@accounts AS uuid[]))
          AND (CAST(@type AS text) IS NULL OR m.type = CAST(@type AS text))
          AND m.tags @> CAST(@tags AS text[])
        ORDER BY pdb.score(m.image_id) DESC
        LIMIT @k
    ) s
), knn AS (
    SELECT d.image_id, row_number() OVER (ORDER BY d.distance, d.image_id) AS rank
    FROM (
        SELECT c.image_id, min(c.distance) AS distance
        FROM (
            SELECT e.image_id, e.embedding <=> CAST(@q AS vector) AS distance
            FROM meme_embedding e
            WHERE e.account_id = ANY(CAST(@accounts AS uuid[]))
              AND e.image_id IN (SELECT fm.image_id FROM meme fm
                                 WHERE fm.account_id = ANY(CAST(@accounts AS uuid[]))
                                   AND (CAST(@type AS text) IS NULL OR fm.type = CAST(@type AS text))
                                   AND fm.tags @> CAST(@tags AS text[]))
            ORDER BY e.embedding <=> CAST(@q AS vector)
            LIMIT @candidates
        ) c
        GROUP BY c.image_id
        ORDER BY distance, c.image_id
        LIMIT @k
    ) d
), fused AS (
    SELECT COALESCE(b.image_id, n.image_id) AS image_id,
           COALESCE(1.0::float8 / (@rrf + b.rank), 0) + COALESCE(1.0::float8 / (@rrf + n.rank), 0) AS score
    FROM bm25 b
    FULL OUTER JOIN knn n ON n.image_id = b.image_id
)
SELECT m.image_id, m.s3_id, m.account_id, m.type, m.hash, m.result, m.result_data, m.result_per_video_slices,
       m.thumb_size, m.image_size, array_to_json(m.tags) AS tags, m.edited, m.tags_edited, m.created, m.updated,
       m.version,
       (SELECT json_agg(json_build_object('Data', e.embedding::real[], 'Model', e.model, 'Type', e.type,
                                          'TimeStart', e.time_start, 'TimeEnd', e.time_end) ORDER BY e.ord)
        FROM meme_embedding e WHERE e.image_id = m.image_id) AS embedding_list,
       f.score
FROM fused f
JOIN meme m ON m.image_id = f.image_id
WHERE (CAST(@after_score AS float8) IS NULL OR (f.score, f.image_id) < (CAST(@after_score AS float8), CAST(@after_id AS uuid)))
ORDER BY f.score DESC, f.image_id DESC
LIMIT @limit`

const pgDeleteByIdSql = `
DELETE FROM meme WHERE image_id = @id AND account_id = ANY(CAST(@accounts AS uuid[]))`

const pgDeleteByAccountIdSql = `
DELETE FROM meme WHERE account_id = ANY(CAST(@accounts AS uuid[]))`

const pgCountRandomSql = `
SELECT count(*) FROM meme
WHERE account_id = ANY(CAST(@accounts AS uuid[])) AND (CAST(@type AS text) IS NULL OR type = CAST(@type AS text))`

const pgRandomSql = `
SELECT m.image_id, m.s3_id, m.account_id, m.type, m.hash, m.result, m.result_data, m.result_per_video_slices,
       m.thumb_size, m.image_size, array_to_json(m.tags) AS tags, m.edited, m.tags_edited, m.created, m.updated,
       m.version,
       (SELECT json_agg(json_build_object('Data', e.embedding::real[], 'Model', e.model, 'Type', e.type,
                                          'TimeStart', e.time_start, 'TimeEnd', e.time_end) ORDER BY e.ord)
        FROM meme_embedding e WHERE e.image_id = m.image_id) AS embedding_list
FROM meme m
WHERE m.account_id = ANY(CAST(@accounts AS uuid[])) AND (CAST(@type AS text) IS NULL OR m.type = CAST(@type AS text))
ORDER BY m.image_id
OFFSET @offset
LIMIT 1`

// A meme that has the new name already loses the old one, so no tag repeats.
const pgRenameTagSql = `
UPDATE meme SET
    tags = CASE WHEN CAST(@new_name AS text) = ANY(tags) THEN array_remove(tags, CAST(@old_name AS text))
                ELSE array_replace(tags, CAST(@old_name AS text), CAST(@new_name AS text)) END,
    version = version + 1, updated = @now
WHERE CAST(@old_name AS text) = ANY(tags)`

const pgRemoveTagSql = `
UPDATE meme SET tags = array_remove(tags, CAST(@name AS text)), version = version + 1, updated = @now
WHERE CAST(@name AS text) = ANY(tags)`

// pgTextArray is sent as one Postgres array literal: gorm would expand a Go
// slice into a list of parameters.
type pgTextArray []string

func (a pgTextArray) Value() (driver.Value, error) {
	var b strings.Builder
	b.WriteByte('{')
	for i, s := range a {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteByte('"')
		b.WriteString(strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s))
		b.WriteByte('"')
	}
	b.WriteByte('}')
	return b.String(), nil
}

// pgUuidArray is sent as one Postgres array literal, as pgTextArray.
type pgUuidArray []uuid.UUID

func (a pgUuidArray) Value() (driver.Value, error) {
	parts := make([]string, len(a))
	for i, id := range a {
		parts[i] = id.String()
	}
	return "{" + strings.Join(parts, ",") + "}", nil
}

// memeRow is a row of the common SELECT.
type memeRow struct {
	ImageId              uuid.UUID `gorm:"column:image_id"`
	S3Id                 uuid.UUID `gorm:"column:s3_id"`
	AccountId            uuid.UUID `gorm:"column:account_id"`
	Type                 string    `gorm:"column:type"`
	Hash                 string    `gorm:"column:hash"`
	Result               string    `gorm:"column:result"`
	ResultData           []byte    `gorm:"column:result_data"`
	ResultPerVideoSlices []byte    `gorm:"column:result_per_video_slices"`
	ThumbSize            []byte    `gorm:"column:thumb_size"`
	ImageSize            []byte    `gorm:"column:image_size"`
	Tags                 []byte    `gorm:"column:tags"`
	Edited               bool      `gorm:"column:edited"`
	TagsEdited           bool      `gorm:"column:tags_edited"`
	Created              int64     `gorm:"column:created"`
	Updated              int64     `gorm:"column:updated"`
	Version              int64     `gorm:"column:version"`
	EmbeddingList        []byte    `gorm:"column:embedding_list"`
	Score                *float64  `gorm:"column:score"`
}

func (r *memeRow) toEntity() (*entity.ElasticImageMetaData, error) {
	m := &entity.ElasticImageMetaData{
		ImageId:    r.ImageId,
		S3Id:       r.S3Id,
		AccountId:  r.AccountId,
		Type:       entity.MetadataType(r.Type),
		Hash:       r.Hash,
		Result:     r.Result,
		Edited:     r.Edited,
		TagsEdited: r.TagsEdited,
		Created:    r.Created,
		Updated:    r.Updated,
		Version:    &r.Version,
	}
	fields := []struct {
		name string
		data []byte
		into any
	}{
		{"result_data", r.ResultData, &m.ResultData},
		{"result_per_video_slices", r.ResultPerVideoSlices, &m.ResultPerVideoSlices},
		{"thumb_size", r.ThumbSize, &m.ThumbSize},
		{"image_size", r.ImageSize, &m.ImageSize},
		{argTags, r.Tags, &m.Tags},
		{"embedding_list", r.EmbeddingList, &m.EmbeddingList},
	}
	for _, f := range fields {
		if len(f.data) == 0 {
			continue
		}
		if err := json.Unmarshal(f.data, f.into); err != nil {
			return nil, fmt.Errorf("meme %s: decode %s failed: %w", r.ImageId, f.name, err)
		}
	}
	// An empty tag list reads as none, as a document never tagged.
	if len(m.Tags) == 0 {
		m.Tags = nil
	}
	return m, nil
}

type PostgresMetadataStorageServiceImpl struct {
	db         *gorm.DB
	validate   *validator.Validate
	slogger    *slog.Logger
	dimensions int
}

func NewPostgresMetadataStorage(cfg *conf.Config, db *gorm.DB, validate *validator.Validate) *PostgresMetadataStorageServiceImpl {
	s := &PostgresMetadataStorageServiceImpl{
		db:       db,
		validate: validate,
		slogger:  slog.With("service", "PostgresMetadataStorage"),
	}
	if cfg.Extracting != nil {
		s.dimensions = cfg.Extracting.EmbeddingDimensions
	}
	return s
}

// Migrate runs after the Postgres migrations (app.Module) and checks that the
// embedding column has the configured dimension: a migration fixes it, the
// config can't change it.
func (p *PostgresMetadataStorageServiceImpl) Migrate(ctx context.Context) error {
	if p.dimensions <= 0 {
		return nil
	}
	var dims int
	if err := p.db.WithContext(ctx).Raw(pgEmbeddingDimensionsSql).Scan(&dims).Error; err != nil {
		return fmt.Errorf("read meme_embedding dimension failed: %w", err)
	}
	if dims != p.dimensions {
		return fmt.Errorf("meme_embedding.embedding has %d dimensions, extracting.embedding-dimensions is %d: "+
			"a new migration must change the column", dims, p.dimensions)
	}
	return nil
}

func (p *PostgresMetadataStorageServiceImpl) Save(ctx context.Context, file *entity.ElasticImageMetaData) error {
	file.Updated = time.Now().UnixMicro()
	return p.save(ctx, file, false)
}

func (p *PostgresMetadataStorageServiceImpl) SaveIfUnchanged(ctx context.Context, file *entity.ElasticImageMetaData) error {
	if file.Version == nil {
		return fmt.Errorf("save if unchanged: id=%s was not read with its version", file.ImageId)
	}
	file.Updated = time.Now().UnixMicro()
	return p.save(ctx, file, true)
}

// Import saves a meme copied from another backend as it is, keeping its
// Updated. It is an upsert, so a copy can be run again.
func (p *PostgresMetadataStorageServiceImpl) Import(ctx context.Context, file *entity.ElasticImageMetaData) error {
	return p.save(ctx, file, false)
}

func (p *PostgresMetadataStorageServiceImpl) save(ctx context.Context, file *entity.ElasticImageMetaData, ifUnchanged bool) error {
	if err := checkEmbeddingVectors(file); err != nil {
		return err
	}
	args, err := memeArgs(file)
	if err != nil {
		return err
	}
	embeddings, err := json.Marshal(file.EmbeddingList)
	if err != nil {
		return fmt.Errorf("save meme %s: encode embeddings failed: %w", file.ImageId, err)
	}

	var version int64
	err = p.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var versions []int64
		if ifUnchanged {
			args["version"] = *file.Version
			if err := tx.Raw(pgUpdateMemeIfUnchangedSql, args).Scan(&versions).Error; err != nil {
				return err
			}
			if len(versions) == 0 {
				return fmt.Errorf("%w: id=%s", ErrDocumentChanged, file.ImageId)
			}
		} else if err := tx.Raw(pgUpsertMemeSql, args).Scan(&versions).Error; err != nil {
			return err
		}
		if len(versions) != 1 {
			return fmt.Errorf("save meme %s: wrote %d rows", file.ImageId, len(versions))
		}
		version = versions[0]

		ids := map[string]any{"image_id": file.ImageId, "account_id": file.AccountId, "embeddings": string(embeddings)}
		if err := tx.Exec(pgDeleteEmbeddingsSql, ids).Error; err != nil {
			return err
		}
		if len(file.EmbeddingList) > 0 {
			if err := tx.Exec(pgInsertEmbeddingsSql, ids).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if errors.Is(err, ErrDocumentChanged) {
		return err
	}
	if err != nil {
		return fmt.Errorf("save metadata document error: id=%s : %w", file.ImageId, err)
	}
	file.Version = &version
	p.slogger.InfoContext(ctx, "Save metadata document", "id", file.ImageId, "version", version)
	return nil
}

func memeArgs(file *entity.ElasticImageMetaData) (map[string]any, error) {
	encode := func(name string, v any) (string, error) {
		b, err := json.Marshal(v)
		if err != nil {
			return "", fmt.Errorf("save meme %s: encode %s failed: %w", file.ImageId, name, err)
		}
		return string(b), nil
	}
	args := map[string]any{
		"image_id":    file.ImageId,
		"s3_id":       file.S3Id,
		"account_id":  file.AccountId,
		argType:       string(file.Type),
		"hash":        file.Hash,
		"result":      file.Result,
		argTags:       pgTextArray(file.Tags),
		"edited":      file.Edited,
		"tags_edited": file.TagsEdited,
		"created":     file.Created,
		"updated":     file.Updated,
	}
	for name, v := range map[string]any{
		"result_data":             file.ResultData,
		"result_per_video_slices": file.ResultPerVideoSlices,
		"thumb_size":              file.ThumbSize,
		"image_size":              file.ImageSize,
	} {
		s, err := encode(name, v)
		if err != nil {
			return nil, err
		}
		args[name] = s
	}
	return args, nil
}

func (p *PostgresMetadataStorageServiceImpl) GetById(ctx context.Context, accountIds []uuid.UUID, id uuid.UUID) (*entity.ElasticImageMetaData, error) {
	results, err := p.query(ctx, p.db, pgGetByIdSql, map[string]any{argId: id, argAccounts: pgUuidArray(accountIds)})
	if err != nil {
		return nil, fmt.Errorf("GetById failed: id: %s error: %w", id, err)
	}
	if len(results) == 0 {
		return nil, nil
	}
	return results[0], nil
}

func (p *PostgresMetadataStorageServiceImpl) GetAll(
	ctx context.Context,
	sortKey entity.ElasticSortKey,
	pageSize int,
) ([]*entity.ElasticImageMetaData, entity.ElasticSortKey, error) {
	results, err := p.query(ctx, p.db, pgGetAllSql, map[string]any{argAfter: cursorId(sortKey, 0), argLimit: pageSize})
	if err != nil {
		return nil, nil, fmt.Errorf("GetAll query failed: %w", err)
	}
	return results, idCursor(results), nil
}

func (p *PostgresMetadataStorageServiceImpl) List(
	ctx context.Context,
	filter entity.ListFilter,
	sortKey entity.ElasticSortKey,
	pageSize int,
) ([]*entity.ElasticImageMetaData, entity.ElasticSortKey, error) {
	var account any
	if filter.AccountId != nil {
		account = *filter.AccountId
	}
	results, err := p.query(ctx, p.db, pgListSql, map[string]any{
		argType:    typeArg(filter.Type),
		"account":  account,
		"untagged": filter.Untagged,
		argAfter:   cursorId(sortKey, 0),
		argLimit:   pageSize,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("List query failed: %w", err)
	}
	return results, idCursor(results), nil
}

func (p *PostgresMetadataStorageServiceImpl) GetByAccountIdOrderByCreated(
	ctx context.Context,
	accountIds []uuid.UUID,
	filter entity.SearchFilter,
	sortKey entity.ElasticSortKey,
	pageSize int,
) ([]*entity.ElasticImageMetaData, entity.ElasticSortKey, error) {
	// The cursor is [created, image_id]; anything else starts over.
	var afterCreated, afterId any
	if len(sortKey) == 2 {
		created, errCreated := strconv.ParseInt(sortKey[0], 10, 64)
		id, errId := uuid.Parse(sortKey[1])
		if errCreated == nil && errId == nil {
			afterCreated, afterId = created, id
		}
	}
	results, err := p.query(ctx, p.db, pgByAccountOrderByCreatedSql, map[string]any{
		argAccounts:     pgUuidArray(accountIds),
		argType:         typeArg(filter.Type),
		argTags:         tagsArg(filter.Tags),
		"after_created": afterCreated,
		"after_id":      afterId,
		argLimit:        pageSize,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("search by account id failed: accountIds=%v sortKey=%v: %w", accountIds, sortKey, err)
	}
	var next entity.ElasticSortKey
	if n := len(results); n > 0 {
		last := results[n-1]
		next = entity.ElasticSortKey{strconv.FormatInt(last.Created, 10), last.ImageId.String()}
	}
	return results, next, nil
}

func (p *PostgresMetadataStorageServiceImpl) GetDuplicatesByHash(
	ctx context.Context,
	accountIds []uuid.UUID,
	hash string,
	excludeIds []uuid.UUID,
	sortKey entity.ElasticSortKey,
	pageSize int,
) ([]*entity.ElasticImageMetaData, entity.ElasticSortKey, error) {
	// Elasticsearch matches nothing for an empty hash; "hash = ''" would
	// match every meme without one.
	if hash == "" {
		return []*entity.ElasticImageMetaData{}, nil, nil
	}
	results, err := p.query(ctx, p.db, pgDuplicatesByHashSql, map[string]any{
		argAccounts: pgUuidArray(accountIds),
		"hash":      hash,
		"exclude":   pgUuidArray(excludeIds),
		argAfter:    cursorId(sortKey, 0),
		argLimit:    pageSize,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("GetDuplicatesByHash failed: hash: %s error: %w", hash, err)
	}
	return results, idCursor(results), nil
}

func (p *PostgresMetadataStorageServiceImpl) GetDuplicatesByEmbeddingOrderByImageId(
	ctx context.Context,
	accountIds []uuid.UUID,
	memeType entity.MetadataType,
	embedding entity.EmbeddingItem,
	excludeIds []uuid.UUID,
	threshold float64,
	sortKey entity.ElasticSortKey,
	pageSize int,
) ([]*entity.ElasticImageMetaData, entity.ElasticSortKey, error) {
	q, err := vectorArg(embedding)
	if err != nil {
		return nil, nil, err
	}
	var results []*entity.ElasticImageMetaData
	err = p.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := setKnnScan(tx); err != nil {
			return err
		}
		results, err = p.query(ctx, tx, pgDuplicatesByEmbeddingSql, map[string]any{
			"q":          q,
			argAccounts:  pgUuidArray(accountIds),
			argType:      string(memeType),
			"exclude":    pgUuidArray(excludeIds),
			"candidates": pgKnnCandidates,
			"k":          pageSize,
			"threshold":  threshold,
			argAfter:     cursorId(sortKey, 0),
		})
		return err
	})
	if err != nil {
		return nil, nil, fmt.Errorf("GetDuplicatesByEmbeddingOrderByImageId query failed: %w", err)
	}
	p.slogger.InfoContext(ctx, "GetDuplicatesByEmbeddingOrderByImageId done", "count", len(results))
	return results, idCursor(results), nil
}

func (p *PostgresMetadataStorageServiceImpl) SearchHybridOrderByScore(
	ctx context.Context,
	accountIds []uuid.UUID,
	query string,
	embedding entity.EmbeddingItem,
	_ string,
	_ float32,
	filter entity.SearchFilter,
	sortKey entity.ElasticSortKey,
	pageSize int,
) ([]*entity.ElasticImageMetaData, entity.ElasticSortKey, error) {
	p.slogger.InfoContext(ctx, "SearchHybridOrderByScore start", "query", query, "tags", filter.Tags, "pageSize", pageSize)
	q, err := vectorArg(embedding)
	if err != nil {
		return nil, nil, err
	}
	// The cursor is [score, image_id]; anything else starts over.
	var afterScore, afterId any
	if len(sortKey) == 2 {
		score, errScore := strconv.ParseFloat(sortKey[0], 64)
		id, errId := uuid.Parse(sortKey[1])
		if errScore == nil && errId == nil {
			afterScore, afterId = score, id
		}
	}

	var rows []memeRow
	err = p.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := setKnnScan(tx); err != nil {
			return err
		}
		return tx.Raw(pgHybridSearchSql, map[string]any{
			"query":       query,
			"q":           q,
			argAccounts:   pgUuidArray(accountIds),
			argType:       typeArg(filter.Type),
			argTags:       tagsArg(filter.Tags),
			"k":           hybridKnnK,
			"candidates":  pgKnnCandidates,
			"rrf":         rrfConstant,
			"after_score": afterScore,
			"after_id":    afterId,
			argLimit:      pageSize,
		}).Scan(&rows).Error
	})
	if err != nil {
		return nil, nil, fmt.Errorf("SearchHybridOrderByScore query failed: %w", err)
	}
	results, err := p.toEntities(rows)
	if err != nil {
		return nil, nil, fmt.Errorf("SearchHybridOrderByScore: %w", err)
	}
	var next entity.ElasticSortKey
	if n := len(rows); n > 0 && rows[n-1].Score != nil {
		next = entity.ElasticSortKey{strconv.FormatFloat(*rows[n-1].Score, 'g', -1, 64), rows[n-1].ImageId.String()}
	}
	p.slogger.InfoContext(ctx, "SearchHybridOrderByScore done", "count", len(results))
	return results, next, nil
}

func (p *PostgresMetadataStorageServiceImpl) DeleteById(ctx context.Context, accountIds []uuid.UUID, id uuid.UUID) error {
	res := p.db.WithContext(ctx).Exec(pgDeleteByIdSql, map[string]any{argId: id, argAccounts: pgUuidArray(accountIds)})
	if res.Error != nil {
		return fmt.Errorf("DeleteById query failed: %w", res.Error)
	}
	p.slogger.InfoContext(ctx, "DeleteById: deleted", "id", id, "rows", res.RowsAffected)
	return nil
}

func (p *PostgresMetadataStorageServiceImpl) DeleteByAccountId(ctx context.Context, accountIds []uuid.UUID) error {
	res := p.db.WithContext(ctx).Exec(pgDeleteByAccountIdSql, map[string]any{argAccounts: pgUuidArray(accountIds)})
	if res.Error != nil {
		return fmt.Errorf("DeleteByAccountId query failed: %w", res.Error)
	}
	p.slogger.InfoContext(ctx, "DeleteByAccountId: deleted", "accountIds", accountIds, "rows", res.RowsAffected)
	return nil
}

func (p *PostgresMetadataStorageServiceImpl) GetRandom(
	ctx context.Context,
	accountIds []uuid.UUID,
	metadataType *entity.MetadataType,
) (*entity.ElasticImageMetaData, error) {
	args := map[string]any{argAccounts: pgUuidArray(accountIds), argType: typeArg(metadataType)}
	var total int64
	if err := p.db.WithContext(ctx).Raw(pgCountRandomSql, args).Scan(&total).Error; err != nil {
		return nil, fmt.Errorf("GetRandom: count failed: %w", err)
	}
	if total == 0 {
		return nil, nil
	}
	args["offset"] = rand.Int63n(total)
	results, err := p.query(ctx, p.db, pgRandomSql, args)
	if err != nil {
		return nil, fmt.Errorf("GetRandom: search failed: %w", err)
	}
	if len(results) == 0 {
		return nil, nil
	}
	return results[0], nil
}

func (p *PostgresMetadataStorageServiceImpl) RenameTag(ctx context.Context, oldName string, newName string) error {
	res := p.db.WithContext(ctx).Exec(pgRenameTagSql, map[string]any{
		"old_name": oldName, "new_name": newName, "now": time.Now().UnixMicro(),
	})
	if res.Error != nil {
		return fmt.Errorf("update tag %q failed: %w", oldName, res.Error)
	}
	p.slogger.InfoContext(ctx, "renamed tag in memes", "tag", oldName, "new", newName, "updated", res.RowsAffected)
	return nil
}

func (p *PostgresMetadataStorageServiceImpl) RemoveTag(ctx context.Context, name string) error {
	res := p.db.WithContext(ctx).Exec(pgRemoveTagSql, map[string]any{argName: name, "now": time.Now().UnixMicro()})
	if res.Error != nil {
		return fmt.Errorf("update tag %q failed: %w", name, res.Error)
	}
	p.slogger.InfoContext(ctx, "removed tag from memes", "tag", name, "updated", res.RowsAffected)
	return nil
}

func (p *PostgresMetadataStorageServiceImpl) query(ctx context.Context, db *gorm.DB, sql string, args map[string]any) ([]*entity.ElasticImageMetaData, error) {
	var rows []memeRow
	if err := db.WithContext(ctx).Raw(sql, args).Scan(&rows).Error; err != nil {
		return nil, err
	}
	return p.toEntities(rows)
}

func (p *PostgresMetadataStorageServiceImpl) toEntities(rows []memeRow) ([]*entity.ElasticImageMetaData, error) {
	results := make([]*entity.ElasticImageMetaData, 0, len(rows))
	for i := range rows {
		item, err := rows[i].toEntity()
		if err != nil {
			return nil, err
		}
		if err := p.validate.Struct(item); err != nil {
			return nil, fmt.Errorf("validation failed: %w", err)
		}
		results = append(results, item)
	}
	return results, nil
}

// setKnnScan lets a filtered HNSW scan go on until it found enough rows
// (pgvector ≥ 0.8), for the rest of the transaction.
func setKnnScan(tx *gorm.DB) error {
	if err := tx.Exec(pgSetKnnScanSql).Error; err != nil {
		return fmt.Errorf("set hnsw.iterative_scan failed: %w", err)
	}
	if err := tx.Exec(pgSetKnnEfSearchSql).Error; err != nil {
		return fmt.Errorf("set hnsw.ef_search failed: %w", err)
	}
	return nil
}

// vectorArg is the embedding in pgvector's text format, which is JSON's.
func vectorArg(embedding entity.EmbeddingItem) (string, error) {
	b, err := json.Marshal(embedding.Data)
	if err != nil {
		return "", fmt.Errorf("encode query vector failed: %w", err)
	}
	return string(b), nil
}

func typeArg(t *entity.MetadataType) any {
	if t == nil {
		return nil
	}
	return string(*t)
}

// tagsArg is the tag filter, normalized; empty matches every meme.
func tagsArg(tags []string) pgTextArray {
	out := make(pgTextArray, 0, len(tags))
	for _, tag := range tags {
		if tag = entity.NormalizeTagName(tag); tag != "" {
			out = append(out, tag)
		}
	}
	return out
}

// cursorId is the image id at index i of a cursor, or nil (start over) if
// the cursor has none.
func cursorId(sortKey entity.ElasticSortKey, i int) any {
	if len(sortKey) != i+1 {
		return nil
	}
	id, err := uuid.Parse(sortKey[i])
	if err != nil {
		return nil
	}
	return id
}

func idCursor(results []*entity.ElasticImageMetaData) entity.ElasticSortKey {
	if len(results) == 0 {
		return nil
	}
	return entity.ElasticSortKey{results[len(results)-1].ImageId.String()}
}
