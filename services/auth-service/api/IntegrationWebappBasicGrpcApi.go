package api

import (
	"context"
	"errors"
	"log/slog"

	"connectrpc.com/connect"
	v1 "github.com/fikohc/memelo/gen/proto/v1"
	"github.com/fikohc/memelo/gen/proto/v1/v1connect"

	"github.com/fikohc/memelo/auth-service/service"
)

type IntegrationWebappBasicGrpcApiImpl struct {
	slogger *slog.Logger
	svc     service.IntegrationWebappBasicService
}

func NewIntegrationWebappBasicGrpcApi(svc service.IntegrationWebappBasicService) v1connect.IntegrationWebappBasicServiceHandler {
	return &IntegrationWebappBasicGrpcApiImpl{
		slogger: slog.With("service", "IntegrationWebappBasicGrpcApi"),
		svc:     svc,
	}
}

func (a *IntegrationWebappBasicGrpcApiImpl) Authorize(ctx context.Context, req *v1.WebappBasicAuthorizeRequest) (*v1.WebappBasicAuthorizeResponse, error) {
	result, err := a.svc.Authorize(ctx, req.Username, req.Password)
	if err != nil {
		return nil, err
	}
	return &v1.WebappBasicAuthorizeResponse{Result: toProtoAuthResult(result)}, nil
}

func (a *IntegrationWebappBasicGrpcApiImpl) Register(ctx context.Context, req *v1.WebappBasicRegisterRequest) (*v1.WebappBasicRegisterResponse, error) {
	result, err := a.svc.Register(ctx, req.Username, req.Password)
	var credErr *service.CredentialsError
	switch {
	case errors.As(err, &credErr):
		// The message is the bare reason, shown to the user as it is.
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New(credErr.Reason))
	case errors.Is(err, service.ErrUsernameTaken):
		return nil, connect.NewError(connect.CodeAlreadyExists, err)
	case err != nil:
		a.slogger.ErrorContext(ctx, "Register failed", "error", err)
		return nil, err
	}
	a.slogger.InfoContext(ctx, "Registered webapp user", "userId", result.UserId)
	return &v1.WebappBasicRegisterResponse{Result: toProtoAuthResult(result)}, nil
}
