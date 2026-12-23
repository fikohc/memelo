package service

import (
	"context"
	"slices"
	"testing"

	"github.com/fikohc/memelo/telegram-service/conf"
	"github.com/fikohc/memelo/telegram-service/entity"
	"github.com/google/uuid"
)

// searchRecorder records what the inline processors ask storage for.
type searchRecorder struct {
	StorageConnector
	params     entity.SearchParams
	randomType string
}

func (s *searchRecorder) ProcessSearchQuery(_ context.Context, _ uuid.UUID, params entity.SearchParams, _ int) (*entity.SearchQueryResult, error) {
	s.params = params
	return &entity.SearchQueryResult{}, nil
}

func (s *searchRecorder) GetRandomMeme(_ context.Context, _ uuid.UUID, mediaType string) (*entity.MemeSearchResult, error) {
	s.randomType = mediaType
	return nil, nil
}

type noResults struct{}

func (noResults) Build(context.Context, []entity.MemeSearchResult, string) ([]any, error) {
	return nil, nil
}

func TestProcessors_PassFilters(t *testing.T) {
	rec := &searchRecorder{}
	cfg := &conf.Config{Inline: &conf.InlineConfig{PageSize: 10}}
	f := NewQueryProcessorFactory(rec, noResults{}, nil, cfg).(*QueryProcessorFactoryImpl)

	for _, c := range []struct {
		query, text, typ string
		tags             []string
	}{
		{"#cat #video dancing -tag:funny", "dancing", "video", []string{"cat", "funny"}},
		{"/delete #cat old", "old", "", []string{"cat"}},
		{"/recompute -tag:dog #notatag x", "#notatag x", "", []string{"dog"}},
	} {
		rec.params = entity.SearchParams{}
		if _, err := f.GetProcessor(c.query).Process(context.Background(), uuid.New(), c.query, nil); err != nil {
			t.Fatalf("%q: %v", c.query, err)
		}
		typ := ""
		if rec.params.Type != nil {
			typ = *rec.params.Type
		}
		if rec.params.Query != c.text || typ != c.typ || !slices.Equal(rec.params.Tags, c.tags) {
			t.Errorf("%q: searched %+v (type %q), want %q %q %v", c.query, rec.params, typ, c.text, c.typ, c.tags)
		}
	}

	for query, want := range map[string]string{"/random": "", "/random #video": "video", "/random -type:image": "image", "/random #cat": ""} {
		rec.randomType = "unset"
		if _, err := f.GetProcessor(query).Process(context.Background(), uuid.New(), query, nil); err != nil {
			t.Fatalf("%q: %v", query, err)
		}
		if rec.randomType != want {
			t.Errorf("%q: random type %q, want %q", query, rec.randomType, want)
		}
	}
}
