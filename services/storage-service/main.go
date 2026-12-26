package main

import (
	"log"
	"log/slog"
	"os"

	"github.com/fikohc/memelo/common/config"
	"github.com/fikohc/memelo/storage-service/app"
	"github.com/fikohc/memelo/storage-service/conf"
	"go.uber.org/fx"
	"go.uber.org/fx/fxevent"
)

func main() {
	config.InitConfig()
	cfg, err := conf.NewConfig()
	if err != nil {
		log.Fatal(err)
	}
	config.InitLogs(cfg.Log)

	// Temporary: storage-service metadata-copy copies the meme metadata from
	// Elasticsearch to Postgres, then exits.
	if len(os.Args) > 1 && os.Args[1] == "metadata-copy" {
		if err := app.RunMetadataCopy(cfg); err != nil {
			log.Fatal(err)
		}
		return
	}

	fx.New(
		fx.WithLogger(func() fxevent.Logger {
			return &fxevent.SlogLogger{Logger: slog.With()}
		}),
		fx.Supply(cfg),
		app.Module(),
		app.KafkaTransport(),
	).Run()
}
