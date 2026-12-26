package api

import (
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"connectrpc.com/connect"
	"github.com/fikohc/memelo/webapp/service"
	"github.com/labstack/echo/v4"
)

var typeTagRe = regexp.MustCompile(`(?i)\s*-type:(image|video)\s*`)

// Handlers serve the memes. Everybody reads the public account and a user
// also their own; the handlers that change memes run behind RequireUser and
// change only the user's own account.
type Handlers struct {
	proxy    service.StorageProxy
	upload   service.UploadService
	jobs     service.MemeJobService
	accounts service.Accounts
	log      *slog.Logger
}

func NewHandlers(proxy service.StorageProxy, upload service.UploadService, jobs service.MemeJobService, accounts service.Accounts) *Handlers {
	return &Handlers{
		proxy:    proxy,
		upload:   upload,
		jobs:     jobs,
		accounts: accounts,
		log:      slog.With("component", "api_handlers"),
	}
}

// user is the logged-in user of a handler behind RequireUser.
func user(c echo.Context) (service.Principal, error) {
	p := principalOf(c)
	if p == nil {
		return service.Principal{}, echo.NewHTTPError(http.StatusUnauthorized, "login required")
	}
	return *p, nil
}

// editable reports whether the request's user may change a meme.
func (h *Handlers) editable(c echo.Context) func(service.MemeResult) bool {
	p := principalOf(c)
	return func(m service.MemeResult) bool { return h.accounts.Owns(p, m.AccountId) }
}

func (h *Handlers) Health(c echo.Context) error {
	return c.String(http.StatusOK, "ok")
}

func (h *Handlers) SearchMemes(c echo.Context) error {
	query := c.QueryParam("q")
	limitStr := c.QueryParam("limit")
	limit := int32(20)
	if limitStr != "" {
		if v, err := strconv.Atoi(limitStr); err == nil && v > 0 && v <= 100 {
			limit = int32(v)
		}
	}

	var pagination *service.Pagination
	if searcher := c.QueryParam("after_searcher"); searcher != "" {
		pagination = &service.Pagination{
			Searcher:     searcher,
			SortingAfter: c.QueryParams()["after_sorting"],
		}
	}

	var metadataType *string
	if match := typeTagRe.FindStringSubmatch(query); match != nil {
		t := strings.ToLower(match[1])
		metadataType = &t
		query = strings.TrimSpace(typeTagRe.ReplaceAllString(query, " "))
	}

	tags := searchTags(c.QueryParams()["tag"])
	result, err := h.proxy.Search(c.Request().Context(), h.accounts.Read(principalOf(c)), query, tags, metadataType, pagination, limit)
	if err != nil {
		h.log.Error("search failed", "error", err)
		return echo.NewHTTPError(http.StatusBadGateway, "upstream search failed")
	}
	return c.JSON(http.StatusOK, searchToResponse(result, h.editable(c)))
}

func (h *Handlers) GetUploadUrl(c echo.Context) error {
	var body struct {
		Mime   string `json:"mime"`
		Length int64  `json:"length"`
	}
	if err := c.Bind(&body); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request body")
	}
	if body.Mime == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "missing mime param")
	}
	if body.Length <= 0 {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid length param")
	}

	result, err := h.upload.GetUploadUrl(c.Request().Context(), body.Mime, body.Length)
	if err != nil {
		h.log.Error("get upload url failed", "error", err)
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to generate upload url")
	}
	return c.JSON(http.StatusOK, uploadUrlToResponse(result))
}

func (h *Handlers) ParseByToken(c echo.Context) error {
	var body struct {
		Token string `json:"token"`
	}
	if err := c.Bind(&body); err != nil || body.Token == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "missing token")
	}

	p, err := user(c)
	if err != nil {
		return err
	}
	jobId, err := h.jobs.SubmitCreate(c.Request().Context(), p, body.Token)
	if err != nil {
		return h.submitError("create meme", err)
	}
	return c.JSON(http.StatusAccepted, JobSubmittedResponse{JobId: jobId})
}

// GetJob reports a meme job; the browser polls it until done or failed.
func (h *Handlers) GetJob(c echo.Context) error {
	p, err := user(c)
	if err != nil {
		return err
	}
	result, err := h.jobs.GetJob(c.Request().Context(), p, c.Param("id"))
	if errors.Is(err, service.ErrJobNotFound) {
		return echo.NewHTTPError(http.StatusNotFound, "job not found")
	}
	if err != nil {
		h.log.Error("get job failed", "error", err)
		return echo.NewHTTPError(http.StatusInternalServerError, "get job failed")
	}
	return c.JSON(http.StatusOK, jobToResponse(result, h.editable(c)))
}

func (h *Handlers) submitError(op string, err error) error {
	switch {
	case errors.Is(err, service.ErrInvalidToken):
		return echo.NewHTTPError(http.StatusBadRequest, "invalid or expired token")
	case errors.Is(err, service.ErrInvalidRequest):
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	case connect.CodeOf(err) == connect.CodeNotFound:
		return echo.NewHTTPError(http.StatusNotFound, "meme not found")
	default:
		h.log.Error(op+" failed", "error", err)
		return echo.NewHTTPError(http.StatusInternalServerError, op+" failed")
	}
}

func (h *Handlers) GetMeme(c echo.Context) error {
	id := c.Param("id")
	result, err := h.proxy.GetMeme(c.Request().Context(), h.accounts.Read(principalOf(c)), id)
	if err != nil {
		if connect.CodeOf(err) == connect.CodeNotFound {
			return echo.NewHTTPError(http.StatusNotFound, "meme not found")
		}
		h.log.Error("get meme failed", "error", err)
		return echo.NewHTTPError(http.StatusBadGateway, "upstream error")
	}
	return c.JSON(http.StatusOK, memeToResponse(*result, h.editable(c)(*result)))
}

func (h *Handlers) UpdateMeme(c echo.Context) error {
	p, err := user(c)
	if err != nil {
		return err
	}
	id := c.Param("id")
	if id == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "missing id")
	}

	var body struct {
		Caption         *string `json:"caption"`
		OnScreenText    *string `json:"on_screen_text"`
		AudioTranscript *string `json:"audio_transcript"`
		AudioTrack      *string `json:"audio_track"`
		// Tags, when present, replace the meme's tags.
		Tags *[]string `json:"tags"`
	}
	if err := c.Bind(&body); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid body")
	}

	params := service.UpdateParams{
		Caption:         body.Caption,
		OnScreenText:    body.OnScreenText,
		AudioTranscript: body.AudioTranscript,
		AudioTrack:      body.AudioTrack,
		Tags:            body.Tags,
	}
	result, err := h.proxy.UpdateMeme(c.Request().Context(), h.accounts.Write(p), id, params)
	if connect.CodeOf(err) == connect.CodeInvalidArgument {
		var ce *connect.Error
		if errors.As(err, &ce) {
			return echo.NewHTTPError(http.StatusBadRequest, ce.Message())
		}
		return echo.NewHTTPError(http.StatusBadRequest, "invalid update")
	}
	if connect.CodeOf(err) == connect.CodeNotFound {
		return echo.NewHTTPError(http.StatusNotFound, "meme not found")
	}
	if err != nil {
		h.log.Error("update meme failed", "error", err)
		return echo.NewHTTPError(http.StatusBadGateway, "upstream update failed")
	}
	return c.JSON(http.StatusOK, memeToResponse(*result, h.editable(c)(*result)))
}

func (h *Handlers) DeleteMeme(c echo.Context) error {
	p, err := user(c)
	if err != nil {
		return err
	}
	id := c.Param("id")
	if id == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "missing id")
	}
	err = h.proxy.DeleteMeme(c.Request().Context(), h.accounts.Write(p), id)
	if connect.CodeOf(err) == connect.CodeNotFound {
		return echo.NewHTTPError(http.StatusNotFound, "meme not found")
	}
	if err != nil {
		h.log.Error("delete meme failed", "error", err)
		return echo.NewHTTPError(http.StatusBadGateway, "upstream delete failed")
	}
	return c.NoContent(http.StatusNoContent)
}

func (h *Handlers) RecomputeMeme(c echo.Context) error {
	p, err := user(c)
	if err != nil {
		return err
	}
	id := c.Param("id")
	if id == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "missing id")
	}
	jobId, err := h.jobs.SubmitRecompute(c.Request().Context(), p, id)
	if err != nil {
		return h.submitError("recompute meme", err)
	}
	return c.JSON(http.StatusAccepted, JobSubmittedResponse{JobId: jobId})
}

func (h *Handlers) UpdateMemeMedia(c echo.Context) error {
	p, err := user(c)
	if err != nil {
		return err
	}
	id := c.Param("id")
	if id == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "missing id")
	}

	field := c.Param("field")
	if field != "original" && field != "thumbnail" {
		return echo.NewHTTPError(http.StatusBadRequest, "field must be 'original' or 'thumbnail'")
	}

	var body struct {
		Token string `json:"token"`
	}
	if err := c.Bind(&body); err != nil || body.Token == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "missing token")
	}

	jobId, err := h.jobs.SubmitUpdateMedia(c.Request().Context(), p, id, field, body.Token)
	if err != nil {
		return h.submitError("update meme media", err)
	}
	return c.JSON(http.StatusAccepted, JobSubmittedResponse{JobId: jobId})
}

// ListTags is the tag vocabulary, for tag suggestions in the search field
// and the tag editor.
func (h *Handlers) ListTags(c echo.Context) error {
	tags, err := h.proxy.ListTags(c.Request().Context())
	if err != nil {
		h.log.Error("list tags failed", "error", err)
		return echo.NewHTTPError(http.StatusBadGateway, "upstream list tags failed")
	}
	return c.JSON(http.StatusOK, tagsToResponse(tags))
}

// searchTags are the search's tag filters: lowercase, without blanks and
// repeats (storage keeps tag names lowercase).
func searchTags(raw []string) []string {
	var tags []string
	for _, t := range raw {
		t = strings.ToLower(strings.TrimSpace(t))
		if t != "" && !slices.Contains(tags, t) {
			tags = append(tags, t)
		}
	}
	return tags
}
