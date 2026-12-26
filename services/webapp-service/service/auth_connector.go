package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"connectrpc.com/connect"
	v1 "github.com/fikohc/memelo/gen/proto/v1"
	"github.com/fikohc/memelo/gen/proto/v1/v1connect"
	"github.com/fikohc/memelo/webapp/conf"
	"github.com/google/uuid"
)

var (
	// ErrBadCredentials: no login has this username and password.
	ErrBadCredentials = errors.New("wrong username or password")
	// ErrUsernameTaken: signup with a username that has a login already.
	ErrUsernameTaken = errors.New("username is taken")
	// ErrInvalidSignup: a username or password a login can't have; a
	// *SignupError says why.
	ErrInvalidSignup = errors.New("invalid signup")
)

// SignupError is ErrInvalidSignup with auth-service's reason, fit to show the
// user.
type SignupError struct {
	Reason string
}

func (e *SignupError) Error() string        { return ErrInvalidSignup.Error() + ": " + e.Reason }
func (e *SignupError) Is(target error) bool { return target == ErrInvalidSignup }

// AuthUser is a user as auth-service knows them.
type AuthUser struct {
	UserId    uuid.UUID
	AccountId uuid.UUID
}

// AuthConnector is auth-service's username/password logins.
type AuthConnector interface {
	// Login: ErrBadCredentials if no login matches.
	Login(ctx context.Context, username, password string) (*AuthUser, error)
	// Signup creates a user with its own account: ErrUsernameTaken or
	// ErrInvalidSignup if it can't.
	Signup(ctx context.Context, username, password string) (*AuthUser, error)
}

type authConnector struct {
	cl v1connect.IntegrationWebappBasicServiceClient
}

func NewAuthConnector(cfg *conf.Config) AuthConnector {
	return &authConnector{cl: v1connect.NewIntegrationWebappBasicServiceClient(http.DefaultClient, cfg.AuthService.Uri)}
}

func (a *authConnector) Login(ctx context.Context, username, password string) (*AuthUser, error) {
	resp, err := a.cl.Authorize(ctx, &v1.WebappBasicAuthorizeRequest{Username: username, Password: password})
	if err != nil {
		return nil, fmt.Errorf("authorize failed: %w", err)
	}
	if resp.GetResult().GetStatus() != v1.AuthStatus_AUTH_STATUS_OK {
		return nil, ErrBadCredentials
	}
	return toAuthUser(resp.GetResult())
}

func (a *authConnector) Signup(ctx context.Context, username, password string) (*AuthUser, error) {
	resp, err := a.cl.Register(ctx, &v1.WebappBasicRegisterRequest{Username: username, Password: password})
	switch connect.CodeOf(err) {
	case connect.CodeAlreadyExists:
		return nil, ErrUsernameTaken
	case connect.CodeInvalidArgument:
		var ce *connect.Error
		if errors.As(err, &ce) {
			return nil, &SignupError{Reason: ce.Message()}
		}
		return nil, ErrInvalidSignup
	}
	if err != nil {
		return nil, fmt.Errorf("register failed: %w", err)
	}
	return toAuthUser(resp.GetResult())
}

func toAuthUser(r *v1.AuthResult) (*AuthUser, error) {
	userId, err := uuid.Parse(r.GetUserId())
	if err != nil {
		return nil, fmt.Errorf("auth-service user id %q: %w", r.GetUserId(), err)
	}
	accountId, err := uuid.Parse(r.GetAccountId())
	if err != nil {
		return nil, fmt.Errorf("auth-service account id %q: %w", r.GetAccountId(), err)
	}
	return &AuthUser{UserId: userId, AccountId: accountId}, nil
}
