package app

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"time"

	"connectrpc.com/connect"
	"github.com/fikohc/memelo/gen/proto/v1/v1connect"
	"go.uber.org/fx"

	"github.com/fikohc/memelo/auth-service/api"
	"github.com/fikohc/memelo/auth-service/conf"
	"github.com/fikohc/memelo/auth-service/middleware"
	"github.com/fikohc/memelo/auth-service/service"
	"github.com/fikohc/memelo/auth-service/storage"
)

func Module() fx.Option {
	return fx.Options(
		fx.Provide(storage.NewGormDb),
		fx.Provide(storage.NewUserStorage),
		fx.Provide(storage.NewIntegrationTelegramStorage),
		fx.Provide(storage.NewIntegrationWebappBasicStorage),

		fx.Provide(service.NewAuthService),
		fx.Provide(service.NewIntegrationTelegramService),
		fx.Provide(service.NewIntegrationWebappBasicService),

		fx.Provide(api.NewAuthGrpcApi),
		fx.Provide(api.NewIntegrationTelegramGrpcApi),
		fx.Provide(api.NewIntegrationWebappBasicGrpcApi),

		fx.Provide(func(c *conf.Config) (net.Listener, error) {
			return net.Listen("tcp", c.Server.ListenAddress)
		}),

		fx.Invoke(func(cfg *conf.Config) error {
			return storage.RunMigrations(cfg, slog.With("service", "Migrator"))
		}),
		fx.Invoke(startup),
	)
}

func startup(
	lc fx.Lifecycle,
	ln net.Listener,
	authApi v1connect.AuthServiceHandler,
	telegramApi v1connect.IntegrationTelegramServiceHandler,
	webappBasicApi v1connect.IntegrationWebappBasicServiceHandler,
) {
	interceptors := connect.WithInterceptors(middleware.NewLoggingInterceptor(slog.With("service", "router")))

	mux := http.NewServeMux()
	mux.Handle(v1connect.NewAuthServiceHandler(authApi, interceptors))
	mux.Handle(v1connect.NewIntegrationTelegramServiceHandler(telegramApi, interceptors))
	mux.Handle(v1connect.NewIntegrationWebappBasicServiceHandler(webappBasicApi, interceptors))
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	// Connect clients speak HTTP/2 without TLS (h2c) inside the cluster.
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	srv := &http.Server{
		Handler:      mux,
		Protocols:    protocols,
		WriteTimeout: time.Second * 30,
	}

	lc.Append(fx.Hook{
		OnStart: func(_ context.Context) error {
			go func() { _ = srv.Serve(ln) }()
			return nil
		},
		OnStop: func(ctx context.Context) error {
			return srv.Shutdown(ctx)
		},
	})
}
