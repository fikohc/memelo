package app

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	commonconfig "github.com/fikohc/memelo/common/config"
	"github.com/fikohc/memelo/common/storage"
	"github.com/fikohc/memelo/webapp/api"
	"github.com/fikohc/memelo/webapp/conf"
	"github.com/fikohc/memelo/webapp/kafka"
	"github.com/fikohc/memelo/webapp/service"
	"github.com/fikohc/memelo/webapp/service/job"
	webstorage "github.com/fikohc/memelo/webapp/storage"
	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"
	"go.uber.org/fx"
)

func jobState(constructor any) any {
	return fx.Annotate(constructor, fx.ResultTags(`group:"webapp_job_states"`))
}

func jobConfig(cfg *conf.Config) job.Config {
	c := cfg.Job
	return job.Config{
		Lease:       time.Duration(c.LeaseSeconds) * time.Second,
		MaxAttempts: c.MaxAttempts,
		Backoff:     time.Duration(c.BackoffMs) * time.Millisecond,
		Deadline:    time.Duration(c.DeadlineSeconds) * time.Second,
		UnsentAfter: time.Duration(c.UnsentSeconds) * time.Second,
		ResendAfter: time.Duration(c.ResendSeconds) * time.Second,
		Retention:   time.Duration(c.RetentionHours) * time.Hour,
		Workers:     c.Workers,
	}
}

func tickInterval(cfg *conf.Config) job.TickInterval {
	return job.TickInterval(time.Duration(cfg.Job.TickMs) * time.Millisecond)
}

func tempStorageConfig(cfg *conf.Config) (*commonconfig.MediaStorageConfig, error) {
	return cfg.TempStorage, nil
}

// JobModule is the meme job engine, its states, its storage and its
// scheduler. It needs a *gorm.DB, the temp bucket's S3 adapter and a
// job.RequestSender; Module and KafkaTransport provide them, tests provide
// fakes.
func JobModule() fx.Option {
	return fx.Options(
		fx.Provide(webstorage.NewJobStorage),
		fx.Provide(webstorage.NewJobObjectStorage),
		// Job states take uploads over into the job's scope: see commonservice.WithJobScope.
		fx.Provide(webstorage.NewTmpDataService),
		fx.Provide(job.NewRegistry),
		fx.Provide(jobConfig),
		fx.Provide(tickInterval),
		fx.Provide(job.NewEngine),

		fx.Provide(jobState(service.NewNewJobState)),
		fx.Provide(jobState(service.NewStoringJobState)),

		fx.Invoke(job.StartScheduler),
	)
}

// Module is the service without its Kafka transport.
func Module() fx.Option {
	return fx.Options(
		fx.Provide(service.NewStorageProxy),
		fx.Provide(tempStorageConfig),
		fx.Provide(storage.NewS3OperationsAdapter),
		fx.Provide(webstorage.NewGormDb),
		fx.Invoke(func(cfg *conf.Config) error {
			return webstorage.RunMigrations(cfg, slog.With("service", "Migrator"))
		}),
		fx.Provide(service.NewUploadService),
		fx.Provide(service.NewMemeJobService),
		fx.Provide(api.NewHandlers),
		fx.Provide(func(c *conf.Config) (net.Listener, error) {
			return net.Listen("tcp", c.Server.ListenAddress)
		}),
		fx.Invoke(startup),
		JobModule(),
	)
}

// KafkaTransport sends job requests to storage-service and consumes its
// results. Registered after the scheduler, the consumer stops first.
func KafkaTransport() fx.Option {
	return fx.Options(
		fx.Provide(kafka.NewProducer),
		fx.Provide(kafka.NewRequestSender),
		fx.Invoke(kafka.StartConsumer),
	)
}

func startup(lc fx.Lifecycle, ln net.Listener, h *api.Handlers, dist embed.FS, cfg *conf.Config) {
	distFS, err := fs.Sub(dist, "frontend/dist")
	if err != nil {
		panic(err)
	}

	baseUrl := ""
	if cfg.Frontend != nil {
		baseUrl = cfg.Frontend.BaseUrl
	}
	cfgData, err := json.Marshal(map[string]string{"baseUrl": baseUrl})
	if err != nil {
		panic(err)
	}
	injection := fmt.Sprintf(`<script>window.__MEMELO_CONFIG__=%s;</script>`, cfgData)
	rawHTML, err := fs.ReadFile(distFS, "index.html")
	if err != nil {
		panic(err)
	}
	indexHTML := []byte(strings.Replace(string(rawHTML), "</head>", injection+"</head>", 1))

	e := echo.New()
	e.HideBanner = true
	e.Use(middleware.Logger())
	e.Use(middleware.Recover())

	e.GET("/api/memes", h.SearchMemes)
	e.POST("/api/memes/get-upload-url", h.GetUploadUrl)
	e.POST("/api/memes/parse-by-token", h.ParseByToken)
	e.GET("/api/memes/:id", h.GetMeme)
	e.PATCH("/api/memes/:id", h.UpdateMeme)
	e.DELETE("/api/memes/:id", h.DeleteMeme)
	e.POST("/api/memes/:id/recompute", h.RecomputeMeme)
	e.POST("/api/memes/:id/update-media/:field", h.UpdateMemeMedia)
	e.GET("/api/jobs/:id", h.GetJob)
	e.GET("/api/tags", h.ListTags)
	e.GET("/api/health", h.Health)

	e.GET("/*", func(c echo.Context) error {
		return c.HTMLBlob(http.StatusOK, indexHTML)
	})

	e.Use(middleware.StaticWithConfig(middleware.StaticConfig{
		Root:       "/",
		Index:      "",
		HTML5:      false,
		Filesystem: http.FS(distFS),
		Skipper: func(c echo.Context) bool {
			return strings.HasPrefix(c.Request().URL.Path, "/api")
		},
	}))

	srv := &http.Server{
		Handler:      e,
		WriteTimeout: 60 * time.Second,
		ReadTimeout:  30 * time.Second,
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
