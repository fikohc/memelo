package main

import (
	"context"
	"log"
	"log/slog"
	"net"
	"net/http"

	"github.com/fikohc/memelo/common/config"
	"github.com/fikohc/memelo/ffmpeg-service/conf"
	"github.com/fikohc/memelo/ffmpeg-service/kafka"
	"github.com/fikohc/memelo/ffmpeg-service/service"
	ffmpegstorage "github.com/fikohc/memelo/ffmpeg-service/storage"
	"go.uber.org/fx"
	"go.uber.org/fx/fxevent"
)

func Startup(lc fx.Lifecycle, cfg *conf.Config) {
	var srv *http.Server
	lc.Append(fx.Hook{
		OnStart: func(ctx context.Context) error {
			mux := http.NewServeMux()
			mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			})

			// Connect clients speak HTTP/2 without TLS (h2c) inside the cluster.
			protocols := new(http.Protocols)
			protocols.SetHTTP1(true)
			protocols.SetUnencryptedHTTP2(true)
			srv = &http.Server{
				Addr:      cfg.Server.ListenAddress,
				Handler:   mux,
				Protocols: protocols,
			}

			ln, err := net.Listen("tcp", cfg.Server.ListenAddress)
			if err != nil {
				return err
			}

			go func() { _ = srv.Serve(ln) }()
			slog.Info("ffmpeg-service started", "addr", cfg.Server.ListenAddress)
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
		fx.Provide(ffmpegstorage.NewTmpDataServiceS3Adapter),
		fx.Provide(ffmpegstorage.NewTmpDataService),
		fx.Provide(ffmpegstorage.NewGormDb),
		fx.Provide(ffmpegstorage.NewFfmpegJobStorage),
		fx.Provide(ffmpegstorage.NewJobObjectStorage),
		fx.Provide(kafka.NewResultPublisher),
		fx.Provide(service.NewFfmpegJobService),
		fx.Invoke(func(cfg *conf.Config) error {
			return ffmpegstorage.RunMigrations(cfg, slog.With("service", "Migrator"))
		}),
		// Registered before Startup so on stop the server shuts down first,
		// and no new job starts after the scheduler released its leases.
		fx.Invoke(service.StartJobScheduler),
		// Registered after the scheduler so on stop it stops consuming first.
		fx.Invoke(kafka.StartRequestConsumer),
		fx.Invoke(Startup),
	).Run()
}
