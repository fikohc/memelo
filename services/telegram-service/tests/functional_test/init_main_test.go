package functional_test

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"log/slog"
	"os"
	"testing"
	"time"

	commonconfig "github.com/fikohc/memelo/common/config"
	commonkafka "github.com/fikohc/memelo/common/kafka"
	"github.com/fikohc/memelo/telegram-service/app"
	"github.com/fikohc/memelo/telegram-service/conf"
	"github.com/fikohc/memelo/telegram-service/service"
	"github.com/fikohc/memelo/telegram-service/service/job"
	tgstorage "github.com/fikohc/memelo/telegram-service/storage"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	tcMinio "github.com/testcontainers/testcontainers-go/modules/minio"
	tcPostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"go.uber.org/fx"
)

const (
	testTempBucket = "test-temp"
	maxAttempts    = 3
)

var (
	testBot         = &fakeBot{}
	testServices    = &fakeServices{}
	testDownloader  = &fakeDownloader{}
	testStorage     = &fakeStorage{}
	testJobs        tgstorage.JobStorage
	testEngine      job.Engine
	testHandler     service.MessageHandlerService
	testMediaCache  tgstorage.MediaFileCacheStorage
	testObjects     tgstorage.JobObjectStorage
	testDb          *sql.DB
	testMinioClient *minio.Client
)

func TestMain(m *testing.M) {
	ctx := context.Background()

	minioContainer, err := tcMinio.Run(ctx, "cgr.dev/chainguard/minio:latest")
	if err != nil {
		log.Fatalf("start minio: %v", err)
	}
	defer func() { _ = minioContainer.Terminate(ctx) }()
	minioEndpoint, err := minioContainer.ConnectionString(ctx)
	if err != nil {
		log.Fatalf("minio connection string: %v", err)
	}
	testMinioClient, err = minio.New(minioEndpoint, &minio.Options{
		Creds: credentials.NewStaticV4(minioContainer.Username, minioContainer.Password, ""),
	})
	if err != nil {
		log.Fatalf("create minio client: %v", err)
	}

	pgContainer, err := tcPostgres.Run(ctx, "postgres:17-alpine",
		tcPostgres.WithDatabase("telegram"),
		tcPostgres.WithUsername("telegram"),
		tcPostgres.WithPassword("telegram"),
		tcPostgres.BasicWaitStrategies(),
	)
	if err != nil {
		log.Fatalf("start postgres: %v", err)
	}
	defer func() { _ = pgContainer.Terminate(ctx) }()
	pgDsn, err := pgContainer.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		log.Fatalf("postgres connection string: %v", err)
	}
	testDb, err = sql.Open("pgx", pgDsn)
	if err != nil {
		log.Fatalf("open postgres: %v", err)
	}
	defer testDb.Close()

	cfg := &conf.Config{
		Log:      &commonconfig.LoggingConfig{Level: "warn"},
		Postgres: &conf.PostgresConfig{Dsn: pgDsn},
		// Paced, but fast: the tests check what reaches the chat, not timing.
		Telegram:    &conf.TelegramConfig{ChatSendIntervalMs: 1, GroupSendIntervalMs: 1, SendsPerSecond: 100000},
		UserAccount: &conf.UserAccountConfig{StaticUuid: "00000000-0000-0000-0000-000000000000"},
		TempStorage: &commonconfig.MediaStorageConfig{
			Endpoint: minioEndpoint, AccessKey: minioContainer.Username, SecretKey: minioContainer.Password, Bucket: testTempBucket,
		},
		// Not connected: the tests replace the Kafka transport.
		Kafka: &conf.KafkaConfig{
			Config: commonkafka.Config{Brokers: "unused:9092"}, GroupId: "telegram-service",
			StorageRequestTopic: "s.req", StorageResponseTopic: "s.res", YoutubeRequestTopic: "y.req", YoutubeResponseTopic: "y.res",
		},
		Job: &conf.JobConfig{
			MaxAttempts: maxAttempts, LeaseSeconds: 5, BackoffMs: 50, DeadlineSeconds: 1800,
			UnsentSeconds: 1, ResendSeconds: 1, RetentionHours: 24, TickMs: 100, Workers: 8,
		},
	}
	if err := cfg.Validate(); err != nil {
		log.Fatalf("test config: %v", err)
	}

	stop, err := startApp(cfg)
	if err != nil {
		log.Fatalf("start app: %v", err)
	}
	code := m.Run()
	stop()
	os.Exit(code)
}

// startApp runs the job engine with the real job storage, Postgres and MinIO;
// Telegram, storage-service, youtube-service and Kafka are fakes.
func startApp(cfg *conf.Config) (func(), error) {
	fxapp := fx.New(
		fx.NopLogger,
		fx.Supply(cfg),
		fx.Provide(tgstorage.NewGormDb),
		fx.Provide(tgstorage.NewTmpDataServiceS3Adapter),
		fx.Provide(tgstorage.NewMediaFileCacheStorage),
		fx.Invoke(func(cfg *conf.Config) error {
			return tgstorage.RunMigrations(cfg, slog.With("service", "Migrator"))
		}),
		app.JobModule(),
		fx.Provide(func() service.BotMessenger { return testBot }),
		fx.Provide(func() job.RequestSender { return testServices }),
		fx.Provide(func() service.TelegramFileDownloader { return testDownloader }),
		fx.Provide(func() service.StorageConnector { return testStorage }),
		fx.Provide(func() service.MediaSizeProber { return fakeSizeProber{} }),
		fx.Provide(func() service.PermissionService { return fakePermissions{} }),
		fx.Provide(service.NewMessageHandlerService),
		fx.Populate(&testJobs, &testEngine, &testHandler, &testMediaCache, &testObjects),
	)
	if err := fxapp.Start(context.Background()); err != nil {
		return nil, fmt.Errorf("start: %w", err)
	}
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = fxapp.Stop(ctx)
	}, nil
}
