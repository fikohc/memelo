package storage

import (
	"context"
	"errors"
	"fmt"

	"github.com/fikohc/memelo/storage-service/conf"
	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/go-playground/validator/v10"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// ErrDocumentChanged: SaveIfUnchanged found the meme changed since it was
// read.
var ErrDocumentChanged = errors.New("metadata document changed since it was read")

// ErrEmbeddingWithoutVector: a meme to save has an embedding without its
// vector. Saving it would drop the meme from vector search and duplicate
// detection.
var ErrEmbeddingWithoutVector = errors.New("embedding without a vector")

func checkEmbeddingVectors(file *entity.MemeMetadata) error {
	for i, emb := range file.EmbeddingList {
		if len(emb.Data) == 0 {
			return fmt.Errorf("save meme %s: embedding %d: %w", file.ImageId, i, ErrEmbeddingWithoutVector)
		}
	}
	return nil
}

// hybridKnnK is the length of each of the two lists hybrid search fuses (text
// and kNN); it must not depend on the page size, or later pages would come
// from a different list.
const hybridKnnK = 500

// MetadataStorageService keeps the meme metadata, in Postgres (ParadeDB).
// Every paged method takes the cursor the previous page returned (empty for
// the first page) and returns the next one, empty when there is none.
type MetadataStorageService interface {
	Save(ctx context.Context, file *entity.MemeMetadata) error

	// GetAll pages through every meme, ordered by ImageId.
	GetAll(
		ctx context.Context,
		after entity.Cursor,
		pageSize int,
	) ([]*entity.MemeMetadata, entity.Cursor, error)

	// List pages through the memes matching filter, ordered by ImageId.
	List(
		ctx context.Context,
		filter entity.ListFilter,
		after entity.Cursor,
		pageSize int,
	) ([]*entity.MemeMetadata, entity.Cursor, error)

	GetById(ctx context.Context, accountIds []uuid.UUID, id uuid.UUID) (*entity.MemeMetadata, error)

	// GetByAccountIdOrderByCreated pages through the accounts' memes, newest
	// first.
	GetByAccountIdOrderByCreated(
		ctx context.Context,
		accountIds []uuid.UUID,
		filter entity.SearchFilter,
		after entity.Cursor,
		pageSize int,
	) ([]*entity.MemeMetadata, entity.Cursor, error)

	// SearchHybridOrderByScore matches query against the extracted text and
	// the tags (a tag match is boosted), fused with a kNN search on the
	// embedding.
	SearchHybridOrderByScore(
		ctx context.Context,
		accountIds []uuid.UUID,
		query string,
		embedding entity.EmbeddingItem,
		filter entity.SearchFilter,
		after entity.Cursor,
		pageSize int,
	) ([]*entity.MemeMetadata, entity.Cursor, error)

	// GetDuplicatesByHash finds up to limit memes with the hash, newest id
	// first. An empty hash matches nothing.
	GetDuplicatesByHash(
		ctx context.Context,
		accountIds []uuid.UUID,
		hash string,
		excludeIds []uuid.UUID,
		limit int,
	) ([]*entity.MemeMetadata, error)

	// GetDuplicatesByEmbeddingOrderByImageId finds up to limit memes of
	// memeType whose best embedding scores at least threshold, on the
	// (1 + cos) / 2 scale. An image is never a duplicate of a video, nor a
	// video of an image.
	GetDuplicatesByEmbeddingOrderByImageId(
		ctx context.Context,
		accountIds []uuid.UUID,
		memeType entity.MetadataType,
		embedding entity.EmbeddingItem,
		excludeIds []uuid.UUID,
		threshold float64,
		limit int,
	) ([]*entity.MemeMetadata, error)

	// SaveIfUnchanged saves a meme read by GetById only if nobody changed it
	// since (its Version); otherwise it returns ErrDocumentChanged.
	SaveIfUnchanged(ctx context.Context, file *entity.MemeMetadata) error

	DeleteById(ctx context.Context, accountIds []uuid.UUID, id uuid.UUID) error
	DeleteByAccountId(ctx context.Context, accountIds []uuid.UUID) error

	GetRandom(ctx context.Context, accountIds []uuid.UUID, metadataType *entity.MetadataType) (*entity.MemeMetadata, error)

	// RenameTag renames a tag in every meme of every account.
	RenameTag(ctx context.Context, oldName string, newName string) error
	// RemoveTag removes a tag from every meme of every account.
	RemoveTag(ctx context.Context, name string) error
}

func NewMetadataStorageService(cfg *conf.Config, db *gorm.DB, validate *validator.Validate) *PostgresMetadataStorageServiceImpl {
	return NewPostgresMetadataStorage(cfg, db, validate)
}
