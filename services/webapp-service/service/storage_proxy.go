package service

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	v1 "github.com/fikohc/memelo/gen/proto/v1"
	"github.com/fikohc/memelo/gen/proto/v1/v1connect"
	"github.com/fikohc/memelo/webapp/conf"
)

type MemeResult struct {
	Id              string `json:"id"`
	Caption         string `json:"caption"`
	Type            string `json:"type"`
	OcrResult       string `json:"ocr_result"`
	OnScreenText    string `json:"on_screen_text"`
	AudioTranscript string `json:"audio_transcript"`
	AudioTrack      string `json:"audio_track"`
	ThumbnailURL    string `json:"thumbnail_url"`
	ThumbnailW      int32  `json:"thumbnail_w"`
	ThumbnailH      int32  `json:"thumbnail_h"`
	OriginalURL     string `json:"original_url"`
	OriginalW       int32  `json:"original_w"`
	OriginalH       int32  `json:"original_h"`
	Status          string `json:"status"`
	Edited          bool   `json:"edited"`
	// Tags are the meme's tags from the tag vocabulary.
	Tags []string `json:"tags"`
}

type UpdateParams struct {
	Caption         *string
	OnScreenText    *string
	AudioTranscript *string
	AudioTrack      *string
}

type Pagination struct {
	Searcher     string   `json:"searcher"`
	SortingAfter []string `json:"sorting_after"`
}

type SearchResult struct {
	Memes    []MemeResult `json:"memes"`
	NextPage *Pagination  `json:"next_page"`
}

type StorageProxy interface {
	Search(ctx context.Context, accountId, query string, metadataType *string, afterId *Pagination, limit int32) (*SearchResult, error)
	GetMeme(ctx context.Context, accountId, id string) (*MemeResult, error)
	UpdateMeme(ctx context.Context, accountId, id string, params UpdateParams) (*MemeResult, error)
	DeleteMeme(ctx context.Context, accountId, id string) error
}

type storageProxy struct {
	searchCl v1connect.SearchServiceClient
	log      *slog.Logger
}

func NewStorageProxy(cfg *conf.Config) (StorageProxy, error) {
	return &storageProxy{
		searchCl: v1connect.NewSearchServiceClient(http.DefaultClient, cfg.StorageService.Uri),
		log:      slog.With("service", "storage_proxy"),
	}, nil
}

func (s *storageProxy) Search(ctx context.Context, accountId, query string, metadataType *string, afterId *Pagination, limit int32) (*SearchResult, error) {
	req := &v1.SearchMemeRequest{
		AccountIds: []string{accountId},
		Query:      query,
		PageSize:   limit,
		Type:       metadataType,
	}
	if afterId != nil && afterId.Searcher != "" {
		req.AfterId = &v1.PipelinePagination{
			Searcher:     afterId.Searcher,
			SortingAfter: afterId.SortingAfter,
		}
	}

	resp, err := s.searchCl.SearchMeme(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("search failed: %w", err)
	}

	memes := make([]MemeResult, len(resp.Results))
	for i, dto := range resp.Results {
		memes[i] = dtoToResult(dto)
	}

	result := &SearchResult{Memes: memes}
	if last := resp.GetLastId(); last != nil && last.GetSearcher() != "" {
		result.NextPage = &Pagination{
			Searcher:     last.GetSearcher(),
			SortingAfter: last.GetSortingAfter(),
		}
	}
	return result, nil
}

func (s *storageProxy) GetMeme(ctx context.Context, accountId, id string) (*MemeResult, error) {
	resp, err := s.searchCl.GetMeme(ctx, &v1.GetMemeRequest{AccountId: accountId, Id: id})
	if err != nil {
		return nil, fmt.Errorf("get meme failed: %w", err)
	}
	result := dtoToResult(resp.GetResult())
	return &result, nil
}

func (s *storageProxy) UpdateMeme(ctx context.Context, accountId, id string, params UpdateParams) (*MemeResult, error) {
	req := &v1.UpdateMemeRequest{
		Id:        id,
		AccountId: accountId,
	}
	req.Caption = params.Caption
	req.OnScreenText = params.OnScreenText
	req.AudioTranscription = params.AudioTranscript
	req.AudioTrack = params.AudioTrack

	resp, err := s.searchCl.UpdateMeme(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("update meme failed: %w", err)
	}
	result := dtoToResult(resp.GetResult())
	return &result, nil
}

func (s *storageProxy) DeleteMeme(ctx context.Context, accountId, id string) error {
	_, err := s.searchCl.DeleteMeme(ctx, &v1.DeleteMemeRequest{AccountId: accountId, Id: id})
	if err != nil {
		return fmt.Errorf("delete meme failed: %w", err)
	}
	return nil
}

func dtoToResult(dto *v1.MemeDto) MemeResult {
	if dto == nil {
		return MemeResult{}
	}
	r := MemeResult{
		Id:              dto.GetId(),
		Caption:         dto.GetCaption(),
		Type:            dto.GetType(),
		OcrResult:       dto.GetOcrResult(),
		OnScreenText:    dto.GetOnScreenText(),
		AudioTranscript: dto.GetAudioTranscript(),
		AudioTrack:      dto.GetAudioTrack(),
		Tags:            dto.GetTags(),
	}
	if thumb := dto.GetImageThumbnail(); thumb != nil {
		r.ThumbnailURL = thumb.GetUrl()
		r.ThumbnailW = thumb.GetImageWidth()
		r.ThumbnailH = thumb.GetImageHeight()
	}
	if orig := dto.GetMediaOriginal(); orig != nil {
		r.OriginalURL = orig.GetUrl()
		r.OriginalW = orig.GetImageWidth()
		r.OriginalH = orig.GetImageHeight()
	}
	r.Edited = dto.GetEdited()
	return r
}
