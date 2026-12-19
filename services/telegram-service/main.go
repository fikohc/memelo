package main

import (
	"context"
	"log"
	"log/slog"
	"net"
	"net/http"

	"github.com/fikohc/memelo/common/config"
	"github.com/fikohc/memelo/telegram-service/app"
	"github.com/fikohc/memelo/telegram-service/conf"
	"github.com/fikohc/memelo/telegram-service/service"
	"go.uber.org/fx"
	"go.uber.org/fx/fxevent"
)

func Startup(lc fx.Lifecycle, cfg *conf.Config, svc service.TelegramBotService) {
	var srv *http.Server
	lc.Append(fx.Hook{
		OnStart: func(ctx context.Context) error {
			if err := svc.RegisterWebhook(); err != nil {
				return err
			}
			mux := http.NewServeMux()
			mux.Handle(service.WebhookPath, svc.Handler())
			mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			})
			srv = &http.Server{
				Addr:    cfg.Server.ListenAddress,
				Handler: mux,
			}
			ln, err := net.Listen("tcp", cfg.Server.ListenAddress)
			if err != nil {
				return err
			}
			go func() { _ = srv.Serve(ln) }()
			return nil
		},
		OnStop: func(ctx context.Context) error {
			svc.Stop()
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
		app.Module(),
		app.KafkaTransport(),
		fx.Invoke(Startup),
	).Run()
}
