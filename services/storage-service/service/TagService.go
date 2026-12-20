package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"unicode/utf8"

	"github.com/fikohc/memelo/storage-service/entity"
	"github.com/fikohc/memelo/storage-service/storage"
	"github.com/google/uuid"
)

// ErrInvalidTag is returned for a tag that fails validation.
var ErrInvalidTag = errors.New("invalid tag")

const (
	maxTagNameLength        = 64
	maxTagDescriptionLength = 512
)

// TagInput is a tag to create or the new values of a tag.
type TagInput struct {
	Name        string
	Description string
	// Threshold overrides the global tagging threshold; nil uses it.
	Threshold *float64
}

// TagService manages the global tag vocabulary. Renaming or deleting a tag
// also renames or removes it in the memes.
type TagService interface {
	List(ctx context.Context) ([]entity.Tag, error)
	Create(ctx context.Context, input TagInput) (*entity.Tag, error)
	Update(ctx context.Context, id uuid.UUID, input TagInput) (*entity.Tag, error)
	Delete(ctx context.Context, id uuid.UUID) error
}

type TagServiceImpl struct {
	tags     storage.TagStorage
	metadata storage.MetadataStorageService
	log      *slog.Logger
}

func NewTagService(tags storage.TagStorage, metadata storage.MetadataStorageService) TagService {
	return &TagServiceImpl{tags: tags, metadata: metadata, log: slog.With("service", "TagService")}
}

func (s *TagServiceImpl) List(ctx context.Context) ([]entity.Tag, error) {
	return s.tags.List(ctx)
}

func (s *TagServiceImpl) Create(ctx context.Context, input TagInput) (*entity.Tag, error) {
	tag, err := toTag(uuid.New(), input)
	if err != nil {
		return nil, err
	}
	return s.tags.Create(ctx, tag)
}

func (s *TagServiceImpl) Update(ctx context.Context, id uuid.UUID, input TagInput) (*entity.Tag, error) {
	tag, err := toTag(id, input)
	if err != nil {
		return nil, err
	}
	old, err := s.tags.GetById(ctx, id)
	if err != nil {
		return nil, err
	}
	updated, err := s.tags.Update(ctx, tag)
	if err != nil {
		return nil, err
	}
	if old.Name != updated.Name {
		// The vocabulary first, so a taken name fails before any meme
		// changes. If the memes can't be renamed, the tag gets its old values
		// back and the update can be retried.
		if err := s.metadata.RenameTag(ctx, old.Name, updated.Name); err != nil {
			if _, rbErr := s.tags.Update(ctx, *old); rbErr != nil {
				s.log.ErrorContext(ctx, "rollback of tag rename failed", "id", id, "name", old.Name, "error", rbErr)
			}
			return nil, fmt.Errorf("rename tag %q to %q in memes: %w", old.Name, updated.Name, err)
		}
	}
	return updated, nil
}

func (s *TagServiceImpl) Delete(ctx context.Context, id uuid.UUID) error {
	tag, err := s.tags.GetById(ctx, id)
	if err != nil {
		return err
	}
	// The memes first: if this fails, the tag is still there to delete again.
	if err := s.metadata.RemoveTag(ctx, tag.Name); err != nil {
		return fmt.Errorf("remove tag %q from memes: %w", tag.Name, err)
	}
	if _, err := s.tags.Delete(ctx, id); err != nil {
		return err
	}
	return nil
}

func toTag(id uuid.UUID, input TagInput) (entity.Tag, error) {
	name := entity.NormalizeTagName(input.Name)
	switch {
	case name == "":
		return entity.Tag{}, fmt.Errorf("%w: name is empty", ErrInvalidTag)
	case utf8.RuneCountInString(name) > maxTagNameLength:
		return entity.Tag{}, fmt.Errorf("%w: name is longer than %d", ErrInvalidTag, maxTagNameLength)
	case utf8.RuneCountInString(input.Description) > maxTagDescriptionLength:
		return entity.Tag{}, fmt.Errorf("%w: description is longer than %d", ErrInvalidTag, maxTagDescriptionLength)
	case input.Threshold != nil && (*input.Threshold <= 0 || *input.Threshold >= 1):
		return entity.Tag{}, fmt.Errorf("%w: threshold %v is not in (0, 1)", ErrInvalidTag, *input.Threshold)
	}
	return entity.Tag{Id: id, Name: name, Description: input.Description, Threshold: input.Threshold}, nil
}
