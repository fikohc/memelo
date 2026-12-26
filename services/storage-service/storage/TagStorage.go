package storage

import (
	"context"
	"errors"
	"fmt"

	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
)

// ErrTagExists is returned when a tag with the same name (ignoring case)
// exists already.
var ErrTagExists = errors.New("tag exists")

// ErrTagNotFound is returned for an unknown tag id.
var ErrTagNotFound = errors.New("tag not found")

const pgUniqueViolation = "23505"

// TagStorage is the global tag vocabulary (table tag).
type TagStorage interface {
	List(ctx context.Context) ([]entity.Tag, error)
	GetById(ctx context.Context, id uuid.UUID) (*entity.Tag, error)
	Create(ctx context.Context, tag entity.Tag) (*entity.Tag, error)
	// Update replaces name, description and threshold of the tag.
	Update(ctx context.Context, tag entity.Tag) (*entity.Tag, error)
	// Delete deletes the tag and returns it; ErrTagNotFound if there is none.
	Delete(ctx context.Context, id uuid.UUID) (*entity.Tag, error)
}

const listTagsSql = `
SELECT * FROM tag ORDER BY name`

const getTagSql = `
SELECT * FROM tag WHERE id = @id`

const createTagSql = `
INSERT INTO tag (id, name, description, threshold) VALUES (@id, @name, @description, @threshold)
RETURNING *`

const updateTagSql = `
UPDATE tag SET name = @name, description = @description, threshold = @threshold, updated_at = now()
WHERE id = @id
RETURNING *`

const deleteTagSql = `
DELETE FROM tag WHERE id = @id
RETURNING *`

type tagStorage struct {
	db *gorm.DB
}

func NewTagStorage(db *gorm.DB) TagStorage {
	return &tagStorage{db: db}
}

func (s *tagStorage) List(ctx context.Context) ([]entity.Tag, error) {
	var tags []entity.Tag
	if err := s.db.WithContext(ctx).Raw(listTagsSql).Scan(&tags).Error; err != nil {
		return nil, fmt.Errorf("tag: list failed: %w", err)
	}
	return tags, nil
}

func (s *tagStorage) GetById(ctx context.Context, id uuid.UUID) (*entity.Tag, error) {
	return s.one(ctx, "get", getTagSql, map[string]any{argId: id})
}

func (s *tagStorage) Create(ctx context.Context, tag entity.Tag) (*entity.Tag, error) {
	return s.one(ctx, "create", createTagSql, tagArgs(tag))
}

func (s *tagStorage) Update(ctx context.Context, tag entity.Tag) (*entity.Tag, error) {
	return s.one(ctx, "update", updateTagSql, tagArgs(tag))
}

func (s *tagStorage) Delete(ctx context.Context, id uuid.UUID) (*entity.Tag, error) {
	return s.one(ctx, "delete", deleteTagSql, map[string]any{argId: id})
}

func tagArgs(tag entity.Tag) map[string]any {
	return map[string]any{
		argId: tag.Id, argName: tag.Name, "description": tag.Description, "threshold": tag.Threshold,
	}
}

// one runs a query returning at most one tag row.
func (s *tagStorage) one(ctx context.Context, op string, query string, args map[string]any) (*entity.Tag, error) {
	var tags []entity.Tag
	if err := s.db.WithContext(ctx).Raw(query, args).Scan(&tags).Error; err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == pgUniqueViolation {
			return nil, fmt.Errorf("tag: %s failed: %w", op, ErrTagExists)
		}
		return nil, fmt.Errorf("tag: %s failed: %w", op, err)
	}
	if len(tags) == 0 {
		return nil, fmt.Errorf("tag: %s failed: id=%v: %w", op, args["id"], ErrTagNotFound)
	}
	return &tags[0], nil
}
