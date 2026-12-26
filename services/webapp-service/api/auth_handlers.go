package api

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/fikohc/memelo/webapp/service"
	"github.com/labstack/echo/v4"
)

// AuthHandlers sign users up, log them in and out.
type AuthHandlers struct {
	auth     service.AuthService
	sessions *Sessions
	log      *slog.Logger
}

func NewAuthHandlers(auth service.AuthService, sessions *Sessions) *AuthHandlers {
	return &AuthHandlers{auth: auth, sessions: sessions, log: slog.With("component", "auth_handlers")}
}

type credentialsRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func bindCredentials(c echo.Context) (credentialsRequest, error) {
	var body credentialsRequest
	if err := c.Bind(&body); err != nil {
		return body, echo.NewHTTPError(http.StatusBadRequest, "invalid request body")
	}
	if strings.TrimSpace(body.Username) == "" || body.Password == "" {
		return body, echo.NewHTTPError(http.StatusBadRequest, "username and password are required")
	}
	return body, nil
}

// Signup creates a user with its own account and logs them in.
func (h *AuthHandlers) Signup(c echo.Context) error {
	body, err := bindCredentials(c)
	if err != nil {
		return err
	}
	session, err := h.auth.Signup(c.Request().Context(), body.Username, body.Password)
	var signupErr *service.SignupError
	switch {
	case errors.As(err, &signupErr):
		return echo.NewHTTPError(http.StatusBadRequest, signupErr.Reason)
	case errors.Is(err, service.ErrInvalidSignup):
		return echo.NewHTTPError(http.StatusBadRequest, "invalid username or password")
	case errors.Is(err, service.ErrUsernameTaken):
		return echo.NewHTTPError(http.StatusConflict, "username is taken")
	case err != nil:
		h.log.Error("signup failed", "error", err)
		return echo.NewHTTPError(http.StatusBadGateway, "signup failed")
	}
	h.sessions.set(c, session.Token, session.Expires)
	return c.JSON(http.StatusCreated, userToResponse(session.Principal))
}

func (h *AuthHandlers) Login(c echo.Context) error {
	body, err := bindCredentials(c)
	if err != nil {
		return err
	}
	session, err := h.auth.Login(c.Request().Context(), body.Username, body.Password)
	switch {
	case errors.Is(err, service.ErrBadCredentials):
		return echo.NewHTTPError(http.StatusUnauthorized, "wrong username or password")
	case err != nil:
		h.log.Error("login failed", "error", err)
		return echo.NewHTTPError(http.StatusBadGateway, "login failed")
	}
	h.sessions.set(c, session.Token, session.Expires)
	return c.JSON(http.StatusOK, userToResponse(session.Principal))
}

// Logout clears the session cookie. Tokens are not revoked: a copied token
// stays valid until it expires.
func (h *AuthHandlers) Logout(c echo.Context) error {
	h.sessions.clear(c)
	return c.NoContent(http.StatusNoContent)
}

// Me is the logged-in user, or null for an anonymous visitor.
func (h *AuthHandlers) Me(c echo.Context) error {
	resp := MeResponse{}
	if p := principalOf(c); p != nil {
		u := userToResponse(*p)
		resp.User = &u
	}
	return c.JSON(http.StatusOK, resp)
}
