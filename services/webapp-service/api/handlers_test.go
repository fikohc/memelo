package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/fikohc/memelo/webapp/conf"
	"github.com/fikohc/memelo/webapp/service"
	"github.com/labstack/echo/v4"
)

// tagsProxy records the tag-related calls the handlers make.
type tagsProxy struct {
	service.StorageProxy
	searchTags []string
	searchText string
	update     service.UpdateParams
	updateErr  error
}

func (p *tagsProxy) Search(_ context.Context, _, query string, tags []string, _ *string, _ *service.Pagination, _ int32) (*service.SearchResult, error) {
	p.searchText, p.searchTags = query, tags
	return &service.SearchResult{}, nil
}

func (p *tagsProxy) UpdateMeme(_ context.Context, _, id string, params service.UpdateParams) (*service.MemeResult, error) {
	p.update = params
	if p.updateErr != nil {
		return nil, p.updateErr
	}
	m := service.MemeResult{Id: id, TagsEdited: params.Tags != nil}
	if params.Tags != nil {
		m.Tags = *params.Tags
	}
	return &m, nil
}

func (p *tagsProxy) ListTags(context.Context) ([]service.TagResult, error) {
	return []service.TagResult{{Name: "cat", Description: "a cat"}, {Name: "dog"}}, nil
}

func serve(t *testing.T, p *tagsProxy, method, target, body string, h func(*Handlers) echo.HandlerFunc, params ...string) *httptest.ResponseRecorder {
	t.Helper()
	e := echo.New()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)
	if len(params) > 0 {
		c.SetParamNames("id")
		c.SetParamValues(params...)
	}
	handlers := NewHandlers(p, nil, nil, &conf.Config{Account: &conf.AccountConfig{Id: "acct"}})
	if err := h(handlers)(c); err != nil {
		var he *echo.HTTPError
		if !errors.As(err, &he) {
			t.Fatalf("handler error: %v", err)
		}
		rec.Code = he.Code
		_ = json.NewEncoder(rec.Body).Encode(map[string]any{"message": he.Message})
	}
	return rec
}

func TestSearchMemes_PassesTags(t *testing.T) {
	p := &tagsProxy{}
	rec := serve(t, p, http.MethodGet, "/api/memes?q=funny&tag=Cat&tag=%20dog%20&tag=cat&tag=", "",
		func(h *Handlers) echo.HandlerFunc { return h.SearchMemes })
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d", rec.Code)
	}
	if p.searchText != "funny" || !slices.Equal(p.searchTags, []string{"cat", "dog"}) {
		t.Errorf("search %q tags %v, want funny [cat dog]", p.searchText, p.searchTags)
	}
}

func TestUpdateMeme_Tags(t *testing.T) {
	p := &tagsProxy{}
	rec := serve(t, p, http.MethodPatch, "/api/memes/m1", `{"tags":["cat"]}`,
		func(h *Handlers) echo.HandlerFunc { return h.UpdateMeme }, "m1")
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d: %s", rec.Code, rec.Body)
	}
	if p.update.Tags == nil || !slices.Equal(*p.update.Tags, []string{"cat"}) || p.update.Caption != nil {
		t.Errorf("update = %+v", p.update)
	}
	var m MemeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil || !m.TagsEdited || !slices.Equal(m.Tags, []string{"cat"}) {
		t.Errorf("response = %s (%v)", rec.Body, err)
	}

	// No tags in the body: the tags are left alone.
	serve(t, p, http.MethodPatch, "/api/memes/m1", `{"caption":"x"}`,
		func(h *Handlers) echo.HandlerFunc { return h.UpdateMeme }, "m1")
	if p.update.Tags != nil {
		t.Errorf("tags = %v, want nil", *p.update.Tags)
	}
}

func TestUpdateMeme_UnknownTagIsBadRequest(t *testing.T) {
	p := &tagsProxy{updateErr: connect.NewError(connect.CodeInvalidArgument, errors.New(`unknown tag: "unicorn"`))}
	rec := serve(t, p, http.MethodPatch, "/api/memes/m1", `{"tags":["unicorn"]}`,
		func(h *Handlers) echo.HandlerFunc { return h.UpdateMeme }, "m1")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "unicorn") {
		t.Errorf("code = %d body = %s, want 400 naming the tag", rec.Code, rec.Body)
	}
}

func TestListTags(t *testing.T) {
	rec := serve(t, &tagsProxy{}, http.MethodGet, "/api/tags", "",
		func(h *Handlers) echo.HandlerFunc { return h.ListTags })
	var resp TagListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || len(resp.Tags) != 2 ||
		resp.Tags[0] != (TagResponse{Name: "cat", Description: "a cat"}) {
		t.Errorf("code %d body %s", rec.Code, rec.Body)
	}
}
