package service

import (
	"errors"
	"fmt"
	"time"

	"github.com/fikohc/memelo/webapp/conf"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// ErrInvalidSession: a session token that is malformed, forged, expired or
// not a session token at all.
var ErrInvalidSession = errors.New("invalid session")

// sessionTokenType tells session tokens from upload tokens, which are signed
// with the same secret but have no typ.
const sessionTokenType = "session"

type sessionClaims struct {
	Account string `json:"acc"`
	Name    string `json:"name"`
	Type    string `json:"typ"`
	jwt.RegisteredClaims
}

// SessionService signs and checks the session tokens of logged-in users.
type SessionService interface {
	// Issue signs a session token for p, valid until expires.
	Issue(p Principal) (token string, expires time.Time, err error)
	// Parse checks a session token; ErrInvalidSession if it isn't valid.
	Parse(token string) (*Principal, error)
}

type sessionService struct {
	secret []byte
	ttl    time.Duration
	now    func() time.Time
}

func NewSessionService(cfg *conf.Config) SessionService {
	return &sessionService{secret: []byte(cfg.Jwt.Secret), ttl: cfg.Jwt.SessionTtl(), now: time.Now}
}

func (s *sessionService) Issue(p Principal) (string, time.Time, error) {
	now := s.now()
	expires := now.Add(s.ttl)
	claims := sessionClaims{
		Account: p.AccountId.String(),
		Name:    p.Username,
		Type:    sessionTokenType,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   p.UserId.String(),
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(expires),
		},
	}
	signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(s.secret)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("sign session token: %w", err)
	}
	return signed, expires, nil
}

func (s *sessionService) Parse(token string) (*Principal, error) {
	var claims sessionClaims
	_, err := jwt.ParseWithClaims(token, &claims,
		func(*jwt.Token) (any, error) { return s.secret, nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithExpirationRequired(),
		jwt.WithTimeFunc(s.now),
	)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidSession, err)
	}
	if claims.Type != sessionTokenType {
		return nil, fmt.Errorf("%w: not a session token", ErrInvalidSession)
	}
	userId, err := uuid.Parse(claims.Subject)
	if err != nil {
		return nil, fmt.Errorf("%w: user id: %w", ErrInvalidSession, err)
	}
	accountId, err := uuid.Parse(claims.Account)
	if err != nil {
		return nil, fmt.Errorf("%w: account id: %w", ErrInvalidSession, err)
	}
	return &Principal{UserId: userId, AccountId: accountId, Username: claims.Name}, nil
}
