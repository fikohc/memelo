package api

import "github.com/fikohc/memelo/webapp/service"

type MemeResponse struct {
	Id              string   `json:"id"`
	Caption         string   `json:"caption"`
	Type            string   `json:"type"`
	OcrResult       string   `json:"ocr_result"`
	OnScreenText    string   `json:"on_screen_text"`
	AudioTranscript string   `json:"audio_transcript"`
	AudioTrack      string   `json:"audio_track"`
	ThumbnailURL    string   `json:"thumbnail_url"`
	ThumbnailW      int32    `json:"thumbnail_w"`
	ThumbnailH      int32    `json:"thumbnail_h"`
	OriginalURL     string   `json:"original_url"`
	OriginalW       int32    `json:"original_w"`
	OriginalH       int32    `json:"original_h"`
	Status          string   `json:"status"`
	Edited          bool     `json:"edited"`
	Tags            []string `json:"tags"`
	TagsEdited      bool     `json:"tags_edited"`
	// Editable: the meme is in the logged-in user's own account, so they may
	// change and delete it.
	Editable bool `json:"editable"`
}

// UserResponse is a logged-in user.
type UserResponse struct {
	UserId   string `json:"user_id"`
	Username string `json:"username"`
}

// MeResponse is the logged-in user; user is null for an anonymous visitor.
type MeResponse struct {
	User *UserResponse `json:"user"`
}

func userToResponse(p service.Principal) UserResponse {
	return UserResponse{UserId: p.UserId.String(), Username: p.Username}
}

type TagResponse struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type TagListResponse struct {
	Tags []TagResponse `json:"tags"`
}

// PaginationResponse is where the next page starts: send both back as
// after_searcher and after_cursor. The cursor is opaque.
type PaginationResponse struct {
	Searcher string `json:"searcher"`
	Cursor   string `json:"cursor"`
}

type SearchResponse struct {
	Memes    []MemeResponse      `json:"memes"`
	NextPage *PaginationResponse `json:"next_page"`
}

type UploadUrlResponse struct {
	UploadUrl  string            `json:"upload_url"`
	FormFields map[string]string `json:"form_fields"`
	Token      string            `json:"token"`
}

func memeToResponse(m service.MemeResult, editable bool) MemeResponse {
	return MemeResponse{
		Id:              m.Id,
		Caption:         m.Caption,
		Type:            m.Type,
		OcrResult:       m.OcrResult,
		OnScreenText:    m.OnScreenText,
		AudioTranscript: m.AudioTranscript,
		AudioTrack:      m.AudioTrack,
		ThumbnailURL:    m.ThumbnailURL,
		ThumbnailW:      m.ThumbnailW,
		ThumbnailH:      m.ThumbnailH,
		OriginalURL:     m.OriginalURL,
		OriginalW:       m.OriginalW,
		OriginalH:       m.OriginalH,
		Status:          m.Status,
		Edited:          m.Edited,
		Tags:            nonNil(m.Tags),
		TagsEdited:      m.TagsEdited,
		Editable:        editable,
	}
}

func tagsToResponse(tags []service.TagResult) TagListResponse {
	resp := TagListResponse{Tags: make([]TagResponse, len(tags))}
	for i, t := range tags {
		resp.Tags[i] = TagResponse{Name: t.Name, Description: t.Description}
	}
	return resp
}

// nonNil keeps an empty list a JSON [] rather than null.
func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func searchToResponse(s *service.SearchResult, editable func(service.MemeResult) bool) SearchResponse {
	memes := make([]MemeResponse, len(s.Memes))
	for i, m := range s.Memes {
		memes[i] = memeToResponse(m, editable(m))
	}
	resp := SearchResponse{Memes: memes}
	if s.NextPage != nil {
		resp.NextPage = &PaginationResponse{
			Searcher: s.NextPage.Searcher,
			Cursor:   s.NextPage.Cursor,
		}
	}
	return resp
}

func uploadUrlToResponse(u *service.GetUploadUrlResult) UploadUrlResponse {
	return UploadUrlResponse{
		UploadUrl:  u.UploadUrl,
		FormFields: u.FormFields,
		Token:      u.Token,
	}
}

type JobSubmittedResponse struct {
	JobId string `json:"job_id"`
}

// JobResponse is a meme job as the browser polls it: status is new, storing,
// done or failed; meme is set once it is done.
type JobResponse struct {
	Id        string        `json:"id"`
	Type      string        `json:"type"`
	Status    string        `json:"status"`
	Done      bool          `json:"done"`
	Failed    bool          `json:"failed"`
	Duplicate bool          `json:"duplicate"`
	Error     string        `json:"error,omitempty"`
	MemeId    string        `json:"meme_id,omitempty"`
	Meme      *MemeResponse `json:"meme,omitempty"`
}

func jobToResponse(j *service.JobResult, editable func(service.MemeResult) bool) JobResponse {
	resp := JobResponse{
		Id:        j.Id,
		Type:      j.Type,
		Status:    j.Status,
		Done:      j.Done,
		Failed:    j.Failed,
		Duplicate: j.Duplicate,
		Error:     j.Error,
		MemeId:    j.MemeId,
	}
	if j.Meme != nil {
		m := memeToResponse(*j.Meme, editable(*j.Meme))
		resp.Meme = &m
	}
	return resp
}
