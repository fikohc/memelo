package service

import (
	"context"
	"strings"
	"time"
)

// Session is a logged-in user and the token that carries their login.
type Session struct {
	Principal Principal
	Token     string
	Expires   time.Time
}

// AuthService signs users up and logs them in.
type AuthService interface {
	// Signup creates a user with its own account and logs them in.
	Signup(ctx context.Context, username, password string) (*Session, error)
	Login(ctx context.Context, username, password string) (*Session, error)
}

type authService struct {
	auth     AuthConnector
	sessions SessionService
}

func NewAuthService(auth AuthConnector, sessions SessionService) AuthService {
	return &authService{auth: auth, sessions: sessions}
}

// normalizeUsername is the form auth-service keeps usernames in.
func normalizeUsername(username string) string {
	return strings.ToLower(strings.TrimSpace(username))
}

func (s *authService) Signup(ctx context.Context, username, password string) (*Session, error) {
	username = normalizeUsername(username)
	user, err := s.auth.Signup(ctx, username, password)
	if err != nil {
		return nil, err
	}
	return s.session(user, username)
}

func (s *authService) Login(ctx context.Context, username, password string) (*Session, error) {
	username = normalizeUsername(username)
	user, err := s.auth.Login(ctx, username, password)
	if err != nil {
		return nil, err
	}
	return s.session(user, username)
}

func (s *authService) session(user *AuthUser, username string) (*Session, error) {
	p := Principal{UserId: user.UserId, AccountId: user.AccountId, Username: username}
	token, expires, err := s.sessions.Issue(p)
	if err != nil {
		return nil, err
	}
	return &Session{Principal: p, Token: token, Expires: expires}, nil
}
