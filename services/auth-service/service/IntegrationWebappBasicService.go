package service

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/fikohc/memelo/auth-service/storage"
	"golang.org/x/crypto/bcrypt"
)

var (
	// ErrInvalidCredentials: a username or password a login can't have; a
	// *CredentialsError says why.
	ErrInvalidCredentials = errors.New("invalid credentials")
	// ErrUsernameTaken: another login has this username.
	ErrUsernameTaken = errors.New("username taken")
)

// CredentialsError is ErrInvalidCredentials with its reason, fit to show the
// user.
type CredentialsError struct {
	Reason string
}

func (e *CredentialsError) Error() string        { return ErrInvalidCredentials.Error() + ": " + e.Reason }
func (e *CredentialsError) Is(target error) bool { return target == ErrInvalidCredentials }

const (
	minPasswordBytes = 8
	// bcrypt hashes at most 72 bytes.
	maxPasswordBytes = 72
)

var usernameRe = regexp.MustCompile(`^[a-z0-9_.-]{3,32}$`)

type IntegrationWebappBasicService interface {
	Authorize(ctx context.Context, username string, password string) (*AuthResult, error)
	// Register creates a user with its own account and a login, without
	// permissions.
	Register(ctx context.Context, username string, password string) (*AuthResult, error)
}

type IntegrationWebappBasicServiceImpl struct {
	links storage.IntegrationWebappBasicStorage
	users storage.UserStorage
	// dummyHash is compared against when no login has the username, so an
	// unknown username takes as long as a wrong password.
	dummyHash []byte
}

func NewIntegrationWebappBasicService(links storage.IntegrationWebappBasicStorage, users storage.UserStorage) (IntegrationWebappBasicService, error) {
	dummy, err := bcrypt.GenerateFromPassword([]byte("dummy-password-never-matches"), bcrypt.DefaultCost)
	if err != nil {
		return nil, fmt.Errorf("hash dummy password failed: %w", err)
	}
	return &IntegrationWebappBasicServiceImpl{links: links, users: users, dummyHash: dummy}, nil
}

// normalizeUsername is the form usernames are stored and looked up in.
func normalizeUsername(username string) string {
	return strings.ToLower(strings.TrimSpace(username))
}

func (s *IntegrationWebappBasicServiceImpl) Authorize(ctx context.Context, username string, password string) (*AuthResult, error) {
	link, err := s.links.FindByUsername(ctx, normalizeUsername(username))
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			_ = bcrypt.CompareHashAndPassword(s.dummyHash, []byte(password))
			return notFoundResult(), nil
		}
		return nil, fmt.Errorf("find webapp basic link failed: %w", err)
	}

	if bcrypt.CompareHashAndPassword([]byte(link.PasswordHash), []byte(password)) != nil {
		return notFoundResult(), nil
	}

	return resultForUser(ctx, s.users, link.UserId)
}

func (s *IntegrationWebappBasicServiceImpl) Register(ctx context.Context, username string, password string) (*AuthResult, error) {
	username = normalizeUsername(username)
	if !usernameRe.MatchString(username) {
		return nil, &CredentialsError{Reason: "username must be 3-32 characters of a-z, 0-9, '_', '.' or '-'"}
	}
	if len(password) < minPasswordBytes || len(password) > maxPasswordBytes {
		return nil, &CredentialsError{Reason: fmt.Sprintf("password must be %d-%d bytes long", minPasswordBytes, maxPasswordBytes)}
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return nil, fmt.Errorf("hash password failed: %w", err)
	}

	userId, err := s.links.CreateUserWithLogin(ctx, username, string(hash))
	if errors.Is(err, storage.ErrUsernameTaken) {
		return nil, ErrUsernameTaken
	}
	if err != nil {
		return nil, fmt.Errorf("create webapp basic user failed: %w", err)
	}

	return resultForUser(ctx, s.users, userId)
}
