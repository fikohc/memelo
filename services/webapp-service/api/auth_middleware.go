package api

import (
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/fikohc/memelo/webapp/conf"
	"github.com/fikohc/memelo/webapp/service"
	"github.com/labstack/echo/v4"
)

// sessionCookie carries the session token. It is HttpOnly: scripts never see it.
const sessionCookie = "memelo_session"

const principalKey = "principal"

// Sessions reads the login of every request from its session cookie and
// sets and clears that cookie.
type Sessions struct {
	sessions   service.SessionService
	cookiePath string
	log        *slog.Logger
}

func NewSessions(sessions service.SessionService, cfg *conf.Config) *Sessions {
	baseUrl := ""
	if cfg.Frontend != nil {
		baseUrl = cfg.Frontend.BaseUrl
	}
	return &Sessions{sessions: sessions, cookiePath: cookiePath(baseUrl), log: slog.With("component", "sessions")}
}

// cookiePath is the path the app is served under: the base URL's path, "/"
// when it has none. The app may sit behind a reverse proxy under a prefix.
func cookiePath(baseUrl string) string {
	path := baseUrl
	if u, err := url.Parse(baseUrl); err == nil {
		path = u.Path
	}
	path = "/" + strings.Trim(path, "/")
	return path
}

// Middleware puts the request's principal into its context: nil, an
// anonymous visitor, without a valid session cookie. An invalid cookie is
// cleared.
func (s *Sessions) Middleware(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		cookie, err := c.Cookie(sessionCookie)
		if err == nil && cookie.Value != "" {
			p, err := s.sessions.Parse(cookie.Value)
			if err != nil {
				s.log.Debug("Ignoring invalid session", "error", err)
				s.clear(c)
			} else {
				c.Set(principalKey, p)
			}
		}
		return next(c)
	}
}

// RequireUser answers 401 to an anonymous visitor.
func RequireUser(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		if principalOf(c) == nil {
			return echo.NewHTTPError(http.StatusUnauthorized, "login required")
		}
		return next(c)
	}
}

// principalOf is the logged-in user of the request; nil if anonymous.
func principalOf(c echo.Context) *service.Principal {
	p, _ := c.Get(principalKey).(*service.Principal)
	return p
}

func (s *Sessions) set(c echo.Context, token string, expires time.Time) {
	c.SetCookie(s.cookie(c, token, int(time.Until(expires).Seconds()), expires))
}

func (s *Sessions) clear(c echo.Context) {
	c.SetCookie(s.cookie(c, "", -1, time.Unix(0, 0)))
}

func (s *Sessions) cookie(c echo.Context, value string, maxAge int, expires time.Time) *http.Cookie {
	return &http.Cookie{
		Name:     sessionCookie,
		Value:    value,
		Path:     s.cookiePath,
		MaxAge:   maxAge,
		Expires:  expires,
		HttpOnly: true,
		// Lax: the browser doesn't send it on cross-site POST, PATCH or DELETE.
		SameSite: http.SameSiteLaxMode,
		// Scheme honors X-Forwarded-Proto behind a reverse proxy.
		Secure: c.Scheme() == "https",
	}
}
