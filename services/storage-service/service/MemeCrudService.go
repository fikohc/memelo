package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"

	"github.com/fikohc/memelo/storage-service/entity"
	storage2 "github.com/fikohc/memelo/storage-service/storage"
)

var ErrMemeNotFound = errors.New("meme not found")

// ErrUnknownTag: an update adds a tag that is not in the vocabulary.
var ErrUnknownTag = errors.New("unknown tag")

type MetadataWithUrls struct {
	Metadata    *entity.ElasticImageMetaData
	UrlThumb    string
	UrlOriginal string
}

type SearchResult struct {
	Result  []*MetadataWithUrls
	AfterID *PipelineAfterID
}

// UpdateMemeInput changes the text fields of a meme. Its media is replaced by
// update_media jobs, submitted via Kafka.
type UpdateMemeInput struct {
	Id uuid.UUID
	// AccountIds: the meme is updated only if it belongs to one of them.
	AccountIds      []uuid.UUID
	OnScreenText    *string
	AudioTranscript *string
	Caption         *string
	AudioTrack      *string
	// Tags, when not nil, replace the meme's tags and mark them hand-edited.
	// A tag the meme doesn't have yet must be in the vocabulary.
	Tags *[]string
}

type MemeCrudService interface {
	SearchMeme(ctx context.Context, accountIds []uuid.UUID, query string, filter entity.SearchFilter, afterId *PipelineAfterID, size int) (*SearchResult, error)
	// GetMeme, DeleteMeme: ErrMemeNotFound unless the meme belongs to one of accountIds.
	GetMeme(ctx context.Context, accountIds []uuid.UUID, id uuid.UUID) (*MetadataWithUrls, error)
	UpdateMeme(ctx context.Context, input UpdateMemeInput) (*MetadataWithUrls, error)
	DeleteMeme(ctx context.Context, accountIds []uuid.UUID, id uuid.UUID) error
	DeleteAll(ctx context.Context, accountIds []uuid.UUID) error
	GetRandomMeme(ctx context.Context, accountIds []uuid.UUID, mediaType entity.MetadataType) (*MetadataWithUrls, error)
}

type MemeCrudServiceImpl struct {
	imageStorageService    storage2.MediaStorageService
	metadataStorageService storage2.MetadataStorageService
	searchService          SearchService
	tags                   storage2.TagStorage
	slogger                *slog.Logger
}

func (m *MemeCrudServiceImpl) SearchMeme(ctx context.Context, accountIds []uuid.UUID, query string, filter entity.SearchFilter, afterId *PipelineAfterID, size int) (*SearchResult, error) {
	elasticData, err := m.searchService.Search(ctx, accountIds, query, filter, afterId, size)
	if err != nil {
		return nil, fmt.Errorf("search_pipeline service failed: %w", err)
	}

	results, err := m.constructMetadataWithUrls(ctx, elasticData.Result)
	if err != nil {
		return nil, err
	}

	return &SearchResult{
		Result:  results,
		AfterID: elasticData.AfterID,
	}, nil
}

func (m *MemeCrudServiceImpl) UpdateMeme(ctx context.Context, input UpdateMemeInput) (*MetadataWithUrls, error) {
	existing, err := m.metadataStorageService.GetById(ctx, input.AccountIds, input.Id)
	if err != nil {
		return nil, fmt.Errorf("get metadata failed: %w", err)
	}
	if existing == nil {
		return nil, ErrMemeNotFound
	}

	if existing.ResultData == nil {
		existing.ResultData = &entity.Result{}
	}

	llmChanged := false
	if input.OnScreenText != nil {
		existing.ResultData.OnScreenText = *input.OnScreenText
		llmChanged = true
	}
	if input.AudioTranscript != nil {
		existing.ResultData.AudioTranscript = *input.AudioTranscript
		llmChanged = true
	}
	if input.Caption != nil {
		existing.ResultData.Caption = *input.Caption
	}
	if input.AudioTrack != nil {
		existing.ResultData.AudioTrack = *input.AudioTrack
		llmChanged = true
	}

	if llmChanged {
		existing.Result = fmt.Sprintf("%s %s %s",
			existing.ResultData.OnScreenText,
			existing.ResultData.AudioTranscript,
			existing.ResultData.AudioTrack)
	}

	textEdited := llmChanged || input.Caption != nil
	if textEdited {
		existing.Edited = true
	}
	if input.Tags != nil {
		tags, err := m.editedTags(ctx, existing.Tags, *input.Tags)
		if err != nil {
			return nil, err
		}
		existing.Tags = tags
		existing.TagsEdited = true
	}

	if err = m.metadataStorageService.Save(ctx, existing); err != nil {
		return nil, fmt.Errorf("save metadata failed: %w", err)
	}

	results, err := m.constructMetadataWithUrls(ctx, []*entity.ElasticImageMetaData{existing})
	if err != nil {
		return nil, fmt.Errorf("add urls to elastic entities failed: %w", err)
	}
	return results[0], nil
}

func (m *MemeCrudServiceImpl) GetMeme(ctx context.Context, accountIds []uuid.UUID, id uuid.UUID) (*MetadataWithUrls, error) {
	existing, err := m.metadataStorageService.GetById(ctx, accountIds, id)
	if err != nil {
		return nil, fmt.Errorf("get metadata failed: %w", err)
	}
	if existing == nil {
		return nil, ErrMemeNotFound
	}
	results, err := m.constructMetadataWithUrls(ctx, []*entity.ElasticImageMetaData{existing})
	if err != nil {
		return nil, fmt.Errorf("add urls failed: %w", err)
	}
	return results[0], nil
}

func (m *MemeCrudServiceImpl) GetRandomMeme(ctx context.Context, accountIds []uuid.UUID, mediaType entity.MetadataType) (*MetadataWithUrls, error) {
	var metadataType *entity.MetadataType
	if mediaType != "" {
		metadataType = &mediaType
	}
	result, err := m.metadataStorageService.GetRandom(ctx, accountIds, metadataType)
	if err != nil {
		return nil, fmt.Errorf("GetRandomMeme: %w", err)
	}
	if result == nil {
		return nil, ErrMemeNotFound
	}
	results, err := m.constructMetadataWithUrls(ctx, []*entity.ElasticImageMetaData{result})
	if err != nil {
		return nil, fmt.Errorf("GetRandomMeme: add urls failed: %w", err)
	}
	return results[0], nil
}

func (m *MemeCrudServiceImpl) DeleteMeme(ctx context.Context, accountIds []uuid.UUID, id uuid.UUID) error {
	metadata, err := m.metadataStorageService.GetById(ctx, accountIds, id)
	if err != nil {
		return fmt.Errorf("get metadataService failed: %w", err)
	}
	if metadata == nil {
		return fmt.Errorf("%w: %s", ErrMemeNotFound, id)
	}

	err1 := m.imageStorageService.Delete(ctx, metadata.S3Id, storageMediaType(metadata.Type, SavedOriginal))
	err2 := m.imageStorageService.Delete(ctx, metadata.S3Id, storageMediaType(metadata.Type, SavedThumb))
	if err := errors.Join(err1, err2); err != nil {
		return fmt.Errorf("delete image failed: %w", err)
	}

	if err = m.metadataStorageService.DeleteById(ctx, accountIds, id); err != nil {
		return fmt.Errorf("delete metadataService failed: %w", err)
	}

	return nil
}

func (m *MemeCrudServiceImpl) DeleteAll(ctx context.Context, accountIds []uuid.UUID) error {
	const pageSize = 100
	var sortKey entity.ElasticSortKey

	for {
		results, nextKey, err := m.metadataStorageService.GetByAccountIdOrderByCreated(ctx, accountIds, entity.SearchFilter{}, sortKey, pageSize)
		if err != nil {
			return fmt.Errorf("list memes failed: %w", err)
		}

		for _, meta := range results {
			errMinioOrig := m.imageStorageService.Delete(ctx, meta.S3Id, storageMediaType(meta.Type, SavedOriginal))
			errMinioThumb := m.imageStorageService.Delete(ctx, meta.S3Id, storageMediaType(meta.Type, SavedThumb))

			if errMinioOrig != nil {
				m.slogger.WarnContext(ctx, "delete s3 image failed", "s3Id", meta.S3Id, "error", errMinioOrig)
			}

			if errMinioThumb != nil {
				m.slogger.WarnContext(ctx, "delete s3 image failed", "s3Id", meta.S3Id, "error", errMinioThumb)
			}

			errElastic := m.metadataStorageService.DeleteById(ctx, accountIds, meta.ImageId)
			if errElastic != nil {
				m.slogger.WarnContext(ctx, "delete elastic failed", "imageId", meta.ImageId, "error", errElastic)
			}
		}

		if len(results) < pageSize {
			break
		}

		sortKey = nextKey
	}
	return nil
}

func (m *MemeCrudServiceImpl) constructMetadataWithUrls(ctx context.Context, elasticData []*entity.ElasticImageMetaData) ([]*MetadataWithUrls, error) {
	results := make([]*MetadataWithUrls, len(elasticData))

	for i, elasticDataObject := range elasticData {

		urlOriginal, err := m.imageStorageService.GetUrl(ctx, elasticDataObject.S3Id, storageMediaType(elasticDataObject.Type, SavedOriginal))
		if err != nil {
			return nil, fmt.Errorf("get original url by %s failed: %w", elasticDataObject.ImageId, err)
		}

		urlThumb, err := m.imageStorageService.GetUrl(ctx, elasticDataObject.S3Id, storageMediaType(elasticDataObject.Type, SavedThumb))
		if err != nil {
			return nil, fmt.Errorf("get thumbnail url by %s failed: %w", elasticDataObject.ImageId, err)
		}

		results[i] = &MetadataWithUrls{
			Metadata:    elasticDataObject,
			UrlThumb:    urlThumb,
			UrlOriginal: urlOriginal,
		}
	}
	return results, nil
}

func NewMemeCrudService(
	imageStore storage2.MediaStorageService,
	metadataStore storage2.MetadataStorageService,
	searchService SearchService,
	tags storage2.TagStorage,
) MemeCrudService {
	return &MemeCrudServiceImpl{
		imageStorageService:    imageStore,
		metadataStorageService: metadataStore,
		searchService:          searchService,
		tags:                   tags,
		slogger:                slog.With("service", "MemeCrudService"),
	}
}

// editedTags normalizes and dedupes a hand-edited tag list. A tag the meme
// has already is kept as it is, even if it left the vocabulary; a new one
// must be in the vocabulary (ErrUnknownTag).
func (m *MemeCrudServiceImpl) editedTags(ctx context.Context, current, edited []string) ([]string, error) {
	has := make(map[string]bool, len(current))
	for _, t := range current {
		has[t] = true
	}
	var known map[string]bool
	tags := make([]string, 0, len(edited))
	seen := make(map[string]bool, len(edited))
	for _, raw := range edited {
		name := entity.NormalizeTagName(raw)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		if !has[name] {
			if known == nil {
				vocabulary, err := m.tags.List(ctx)
				if err != nil {
					return nil, fmt.Errorf("list tags: %w", err)
				}
				known = make(map[string]bool, len(vocabulary))
				for _, t := range vocabulary {
					known[t.Name] = true
				}
			}
			if !known[name] {
				return nil, fmt.Errorf("%w: %q", ErrUnknownTag, name)
			}
		}
		tags = append(tags, name)
	}
	return tags, nil
}
