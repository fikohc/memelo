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
	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
)

const publicAccount = "00000000-0000-0000-0000-000000000000"

var (
	alice = service.Principal{
		UserId:    uuid.MustParse("11111111-1111-1111-1111-111111111111"),
		AccountId: uuid.MustParse("aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"),
		Username:  "alice",
	}
	aliceAccount = alice.AccountId.String()
)

// fakeProxy records the account ids and arguments of the calls the handlers
// make. Its memes belong to memeAccount.
type fakeProxy struct {
	service.StorageProxy
	memeAccount string

	searchIds  []string
	searchTags []string
	searchText string
	getIds     []string
	updateIds  []string
	update     service.UpdateParams
	updateErr  error
	deleteIds  []string
	deleteErr  error
	calls      int
}

func (p *fakeProxy) Search(_ context.Context, accountIds []string, query string, tags []string, _ *string, _ *service.Pagination, _ int32) (*service.SearchResult, error) {
	p.calls++
	p.searchIds, p.searchText, p.searchTags = accountIds, query, tags
	return &service.SearchResult{Memes: []service.MemeResult{
		{Id: "own", AccountId: aliceAccount},
		{Id: "public", AccountId: publicAccount},
	}}, nil
}

func (p *fakeProxy) GetMeme(_ context.Context, accountIds []string, id string) (*service.MemeResult, error) {
	p.calls++
	p.getIds = accountIds
	return &service.MemeResult{Id: id, AccountId: p.memeAccount}, nil
}

func (p *fakeProxy) UpdateMeme(_ context.Context, accountIds []string, id string, params service.UpdateParams) (*service.MemeResult, error) {
	p.calls++
	p.updateIds, p.update = accountIds, params
	if p.updateErr != nil {
		return nil, p.updateErr
	}
	m := service.MemeResult{Id: id, AccountId: p.memeAccount, TagsEdited: params.Tags != nil}
	if params.Tags != nil {
		m.Tags = *params.Tags
	}
	return &m, nil
}

func (p *fakeProxy) DeleteMeme(_ context.Context, accountIds []string, _ string) error {
	p.calls++
	p.deleteIds = accountIds
	return p.deleteErr
}

func (p *fakeProxy) ListTags(context.Context) ([]service.TagResult, error) {
	return []service.TagResult{{Name: "cat", Description: "a cat"}, {Name: "dog"}}, nil
}

// fakeAuth signs alice up and logs her in, or fails with err.
type fakeAuth struct {
	sessions service.SessionService
	err      error
	username string
	password string
}

func (a *fakeAuth) session(username, password string) (*service.Session, error) {
	a.username, a.password = username, password
	if a.err != nil {
		return nil, a.err
	}
	token, expires, err := a.sessions.Issue(alice)
	if err != nil {
		return nil, err
	}
	return &service.Session{Principal: alice, Token: token, Expires: expires}, nil
}

func (a *fakeAuth) Signup(_ context.Context, username, password string) (*service.Session, error) {
	return a.session(username, password)
}

func (a *fakeAuth) Login(_ context.Context, username, password string) (*service.Session, error) {
	return a.session(username, password)
}

type testServer struct {
	e        *echo.Echo
	proxy    *fakeProxy
	auth     *fakeAuth
	sessions service.SessionService
}

func newTestServer(t *testing.T, baseUrl string) *testServer {
	t.Helper()
	cfg := &conf.Config{
		Account:  &conf.AccountConfig{Id: publicAccount},
		Jwt:      &conf.JwtConfig{Secret: "test-secret"},
		Frontend: &conf.FrontendConfig{BaseUrl: baseUrl},
	}
	accounts, err := service.NewAccounts(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s := &testServer{e: echo.New(), proxy: &fakeProxy{memeAccount: aliceAccount}, sessions: service.NewSessionService(cfg)}
	s.auth = &fakeAuth{sessions: s.sessions}
	sessions := NewSessions(s.sessions, cfg)
	RegisterRoutes(s.e, NewHandlers(s.proxy, nil, nil, accounts), NewAuthHandlers(s.auth, sessions), sessions)
	return s
}

// loginCookie is a valid session cookie for p.
func (s *testServer) loginCookie(t *testing.T, p service.Principal) *http.Cookie {
	t.Helper()
	token, _, err := s.sessions.Issue(p)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Cookie{Name: sessionCookie, Value: token}
}

func (s *testServer) do(method, target, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	s.e.ServeHTTP(rec, req)
	return rec
}

// responseCookie is the session cookie the response sets; nil if none.
func responseCookie(rec *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookie {
			return c
		}
	}
	return nil
}

func TestSearchMemes_PassesTags(t *testing.T) {
	s := newTestServer(t, "")
	rec := s.do(http.MethodGet, "/api/memes?q=funny&tag=Cat&tag=%20dog%20&tag=cat&tag=", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d", rec.Code)
	}
	if s.proxy.searchText != "funny" || !slices.Equal(s.proxy.searchTags, []string{"cat", "dog"}) {
		t.Errorf("search %q tags %v, want funny [cat dog]", s.proxy.searchText, s.proxy.searchTags)
	}
}

func TestSearchMemes_AnonymousReadsThePublicAccount(t *testing.T) {
	s := newTestServer(t, "")
	rec := s.do(http.MethodGet, "/api/memes", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d", rec.Code)
	}
	if !slices.Equal(s.proxy.searchIds, []string{publicAccount}) {
		t.Errorf("account ids = %v, want the public account", s.proxy.searchIds)
	}
	var resp SearchResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	for _, m := range resp.Memes {
		if m.Editable {
			t.Errorf("meme %s is editable for an anonymous visitor", m.Id)
		}
	}
}

func TestSearchMemes_UserReadsOwnAndPublicAccounts(t *testing.T) {
	s := newTestServer(t, "")
	rec := s.do(http.MethodGet, "/api/memes", "", s.loginCookie(t, alice))
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d", rec.Code)
	}
	if !slices.Equal(s.proxy.searchIds, []string{aliceAccount, publicAccount}) {
		t.Errorf("account ids = %v, want [own public]", s.proxy.searchIds)
	}
	var resp SearchResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	editable := map[string]bool{}
	for _, m := range resp.Memes {
		editable[m.Id] = m.Editable
	}
	if !editable["own"] || editable["public"] {
		t.Errorf("editable = %v, want only the own meme", editable)
	}
}

func TestGetMeme_ReadsOwnAndPublicAccounts(t *testing.T) {
	s := newTestServer(t, "")
	s.do(http.MethodGet, "/api/memes/m1", "", nil)
	if !slices.Equal(s.proxy.getIds, []string{publicAccount}) {
		t.Errorf("anonymous account ids = %v", s.proxy.getIds)
	}
	rec := s.do(http.MethodGet, "/api/memes/m1", "", s.loginCookie(t, alice))
	if !slices.Equal(s.proxy.getIds, []string{aliceAccount, publicAccount}) {
		t.Errorf("user account ids = %v", s.proxy.getIds)
	}
	var m MemeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil || !m.Editable {
		t.Errorf("response = %s (%v), want an editable meme", rec.Body, err)
	}
}

func TestWrites_AnonymousIsUnauthorized(t *testing.T) {
	cases := []struct{ method, target, body string }{
		{http.MethodPost, "/api/memes/get-upload-url", `{"mime":"image/jpeg","length":1}`},
		{http.MethodPost, "/api/memes/parse-by-token", `{"token":"t"}`},
		{http.MethodPatch, "/api/memes/m1", `{"caption":"x"}`},
		{http.MethodDelete, "/api/memes/m1", ""},
		{http.MethodPost, "/api/memes/m1/recompute", ""},
		{http.MethodPost, "/api/memes/m1/update-media/original", `{"token":"t"}`},
		{http.MethodGet, "/api/jobs/j1", ""},
	}
	for _, c := range cases {
		s := newTestServer(t, "")
		rec := s.do(c.method, c.target, c.body, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s: code = %d, want 401", c.method, c.target, rec.Code)
		}
		if s.proxy.calls != 0 {
			t.Errorf("%s %s: storage was called", c.method, c.target)
		}
	}
}

func TestUpdateMeme_Tags(t *testing.T) {
	s := newTestServer(t, "")
	cookie := s.loginCookie(t, alice)
	rec := s.do(http.MethodPatch, "/api/memes/m1", `{"tags":["cat"]}`, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d: %s", rec.Code, rec.Body)
	}
	if !slices.Equal(s.proxy.updateIds, []string{aliceAccount}) {
		t.Errorf("account ids = %v, want only the own account", s.proxy.updateIds)
	}
	if s.proxy.update.Tags == nil || !slices.Equal(*s.proxy.update.Tags, []string{"cat"}) || s.proxy.update.Caption != nil {
		t.Errorf("update = %+v", s.proxy.update)
	}
	var m MemeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil || !m.TagsEdited || !slices.Equal(m.Tags, []string{"cat"}) {
		t.Errorf("response = %s (%v)", rec.Body, err)
	}

	// No tags in the body: the tags are left alone.
	s.do(http.MethodPatch, "/api/memes/m1", `{"caption":"x"}`, cookie)
	if s.proxy.update.Tags != nil {
		t.Errorf("tags = %v, want nil", *s.proxy.update.Tags)
	}
}

func TestUpdateMeme_UnknownTagIsBadRequest(t *testing.T) {
	s := newTestServer(t, "")
	s.proxy.updateErr = connect.NewError(connect.CodeInvalidArgument, errors.New(`unknown tag: "unicorn"`))
	rec := s.do(http.MethodPatch, "/api/memes/m1", `{"tags":["unicorn"]}`, s.loginCookie(t, alice))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "unicorn") {
		t.Errorf("code = %d body = %s, want 400 naming the tag", rec.Code, rec.Body)
	}
}

func TestDeleteMeme_OwnAccountOnly(t *testing.T) {
	s := newTestServer(t, "")
	cookie := s.loginCookie(t, alice)
	rec := s.do(http.MethodDelete, "/api/memes/m1", "", cookie)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("code = %d", rec.Code)
	}
	if !slices.Equal(s.proxy.deleteIds, []string{aliceAccount}) {
		t.Errorf("account ids = %v, want only the own account", s.proxy.deleteIds)
	}

	// A meme of another account (e.g. a public one) is not found.
	s.proxy.deleteErr = connect.NewError(connect.CodeNotFound, errors.New("meme not found"))
	if rec := s.do(http.MethodDelete, "/api/memes/public", "", cookie); rec.Code != http.StatusNotFound {
		t.Errorf("code = %d, want 404", rec.Code)
	}
}

func TestListTags(t *testing.T) {
	s := newTestServer(t, "")
	rec := s.do(http.MethodGet, "/api/tags", "", nil)
	var resp TagListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || len(resp.Tags) != 2 ||
		resp.Tags[0] != (TagResponse{Name: "cat", Description: "a cat"}) {
		t.Errorf("code %d body %s", rec.Code, rec.Body)
	}
}

func TestLogin_SetsSessionCookie_MeAndLogout(t *testing.T) {
	s := newTestServer(t, "")
	rec := s.do(http.MethodPost, "/api/auth/login", `{"username":"alice","password":"pw"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("login code = %d: %s", rec.Code, rec.Body)
	}
	if s.auth.username != "alice" || s.auth.password != "pw" {
		t.Errorf("credentials = %q %q", s.auth.username, s.auth.password)
	}
	cookie := responseCookie(rec)
	if cookie == nil || cookie.Value == "" || !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode ||
		cookie.Path != "/" || cookie.MaxAge <= 0 || cookie.Secure {
		t.Fatalf("session cookie = %+v", cookie)
	}
	var user UserResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &user); err != nil || user != (UserResponse{UserId: alice.UserId.String(), Username: "alice"}) {
		t.Errorf("login response = %s (%v)", rec.Body, err)
	}

	var me MeResponse
	rec = s.do(http.MethodGet, "/api/auth/me", "", &http.Cookie{Name: sessionCookie, Value: cookie.Value})
	if err := json.Unmarshal(rec.Body.Bytes(), &me); err != nil || me.User == nil || me.User.Username != "alice" {
		t.Errorf("me = %s (%v)", rec.Body, err)
	}

	rec = s.do(http.MethodPost, "/api/auth/logout", "", &http.Cookie{Name: sessionCookie, Value: cookie.Value})
	if rec.Code != http.StatusNoContent {
		t.Errorf("logout code = %d", rec.Code)
	}
	if c := responseCookie(rec); c == nil || c.Value != "" || c.MaxAge >= 0 {
		t.Errorf("logout cookie = %+v, want it cleared", c)
	}

	rec = s.do(http.MethodGet, "/api/auth/me", "", nil)
	if strings.TrimSpace(rec.Body.String()) != `{"user":null}` {
		t.Errorf("anonymous me = %s", rec.Body)
	}
}

func TestLogin_Errors(t *testing.T) {
	s := newTestServer(t, "")
	s.auth.err = service.ErrBadCredentials
	rec := s.do(http.MethodPost, "/api/auth/login", `{"username":"alice","password":"wrong"}`, nil)
	if rec.Code != http.StatusUnauthorized || responseCookie(rec) != nil {
		t.Errorf("bad credentials: code = %d cookie = %v, want 401 without a cookie", rec.Code, responseCookie(rec))
	}
	if rec := s.do(http.MethodPost, "/api/auth/login", `{"username":"alice"}`, nil); rec.Code != http.StatusBadRequest {
		t.Errorf("no password: code = %d, want 400", rec.Code)
	}
}

func TestSignup(t *testing.T) {
	s := newTestServer(t, "")
	rec := s.do(http.MethodPost, "/api/auth/signup", `{"username":"alice","password":"long-password"}`, nil)
	if rec.Code != http.StatusCreated || responseCookie(rec) == nil {
		t.Fatalf("signup: code = %d cookie = %v, want 201 with a cookie", rec.Code, responseCookie(rec))
	}

	s.auth.err = service.ErrUsernameTaken
	if rec := s.do(http.MethodPost, "/api/auth/signup", `{"username":"alice","password":"long-password"}`, nil); rec.Code != http.StatusConflict {
		t.Errorf("taken: code = %d, want 409", rec.Code)
	}

	s.auth.err = &service.SignupError{Reason: "password must be 8-72 bytes long"}
	rec = s.do(http.MethodPost, "/api/auth/signup", `{"username":"alice","password":"short"}`, nil)
	var body struct{ Message string }
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusBadRequest ||
		body.Message != "password must be 8-72 bytes long" {
		t.Errorf("invalid: code = %d body = %s, want 400 with the reason", rec.Code, rec.Body)
	}
}

func TestInvalidSessionCookie_IsAnonymousAndCleared(t *testing.T) {
	s := newTestServer(t, "")
	rec := s.do(http.MethodGet, "/api/memes", "", &http.Cookie{Name: sessionCookie, Value: "garbage"})
	if rec.Code != http.StatusOK || !slices.Equal(s.proxy.searchIds, []string{publicAccount}) {
		t.Errorf("code = %d account ids = %v, want an anonymous search", rec.Code, s.proxy.searchIds)
	}
	if c := responseCookie(rec); c == nil || c.MaxAge >= 0 {
		t.Errorf("cookie = %+v, want it cleared", c)
	}
	if rec := s.do(http.MethodDelete, "/api/memes/m1", "", &http.Cookie{Name: sessionCookie, Value: "garbage"}); rec.Code != http.StatusUnauthorized {
		t.Errorf("delete with an invalid cookie: code = %d, want 401", rec.Code)
	}
}

func TestSessionCookie_PathAndSecureBehindProxy(t *testing.T) {
	s := newTestServer(t, "/memelo/")
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"username":"alice","password":"pw"}`))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	req.Header.Set(echo.HeaderXForwardedProto, "https")
	// echo trusts forwarding headers only from a private or loopback peer,
	// such as the ingress controller's pod.
	req.RemoteAddr = "10.0.0.7:41234"
	rec := httptest.NewRecorder()
	s.e.ServeHTTP(rec, req)
	c := responseCookie(rec)
	if c == nil || c.Path != "/memelo" || !c.Secure {
		t.Errorf("cookie = %+v, want path /memelo and secure", c)
	}
}

func TestCookiePath(t *testing.T) {
	cases := map[string]string{
		"":                         "/",
		"/":                        "/",
		"/memelo/":                 "/memelo",
		"memelo":                   "/memelo",
		"https://example.com/app/": "/app",
		"https://example.com":      "/",
	}
	for baseUrl, want := range cases {
		if got := cookiePath(baseUrl); got != want {
			t.Errorf("cookiePath(%q) = %q, want %q", baseUrl, got, want)
		}
	}
}
