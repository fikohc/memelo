package main

import (
	"context"
	"log"
	"log/slog"
	"net"
	"net/http"

	"github.com/fikohc/memelo/common/config"
	"github.com/fikohc/memelo/gen/proto/v1/v1connect"
	"github.com/fikohc/memelo/youtube-service/api"
	"github.com/fikohc/memelo/youtube-service/conf"
	"github.com/fikohc/memelo/youtube-service/kafka"
	"github.com/fikohc/memelo/youtube-service/service"
	ytstorage "github.com/fikohc/memelo/youtube-service/storage"
	"go.uber.org/fx"
	"go.uber.org/fx/fxevent"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"
)

func Startup(lc fx.Lifecycle, cfg *conf.Config, apiHandler *api.YouTubeServiceApi) {
	var srv *http.Server
	lc.Append(fx.Hook{
		OnStart: func(ctx context.Context) error {
			mux := http.NewServeMux()
			mux.Handle(v1connect.NewYouTubeServiceHandler(apiHandler))
			mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			})

			srv = &http.Server{
				Addr:    cfg.Server.ListenAddress,
				Handler: h2c.NewHandler(mux, &http2.Server{}),
			}

			ln, err := net.Listen("tcp", cfg.Server.ListenAddress)
			if err != nil {
				return err
			}

			go func() { _ = srv.Serve(ln) }()
			slog.Info("youtube-service started", "addr", cfg.Server.ListenAddress)
			return nil
		},
		OnStop: func(ctx context.Context) error {
			return srv.Shutdown(ctx)
		},
	})
}

func main() {
	config.InitConfig()
	cfg, err := conf.NewConfig()
	if err != nil {
		log.Fatal(err)
	}

	config.InitLogs(cfg.Log)

	fx.New(
		fx.WithLogger(func() fxevent.Logger {
			return &fxevent.SlogLogger{Logger: slog.With()}
		}),
		fx.Supply(cfg),
		fx.Provide(ytstorage.NewTmpDataServiceS3Adapter),
		fx.Provide(ytstorage.NewTmpDataService),
		fx.Provide(ytstorage.NewGormDb),
		fx.Provide(ytstorage.NewDownloadJobStorage),
		fx.Provide(kafka.NewResultPublisher),
		fx.Provide(service.NewYouTubeDownloader),
		fx.Provide(service.NewVideoJobService),
		fx.Provide(api.NewYouTubeServiceApi),
		fx.Invoke(func(cfg *conf.Config) error {
			return ytstorage.RunMigrations(cfg, slog.With("service", "Migrator"))
		}),
		// Registered before Startup so on stop the server shuts down first,
		// and no new job starts after the scheduler released its leases.
		fx.Invoke(service.StartJobScheduler),
		// Registered after the scheduler so on stop it stops consuming first.
		fx.Invoke(kafka.StartRequestConsumer),
		fx.Invoke(Startup),
	).Run()
}
