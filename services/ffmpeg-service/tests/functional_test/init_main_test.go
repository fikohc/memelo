package functional_test

import (
	"context"
	"log"
	"log/slog"
	"os"
	"testing"

	"github.com/fikohc/memelo/ffmpeg-service/conf"
	ffmpegstorage "github.com/fikohc/memelo/ffmpeg-service/storage"
	tcPostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"gorm.io/gorm"
)

const (
	testDbUser     = "ffmpeg_test"
	testDbPassword = "ffmpeg_test"
	testDbName     = "ffmpeg_test"
)

var (
	testDb      *gorm.DB
	testDsn     string
	testStorage ffmpegstorage.FfmpegJobStorage
	testObjects ffmpegstorage.JobObjectStorage
)

func TestMain(m *testing.M) {
	ctx := context.Background()

	pgContainer, err := tcPostgres.Run(ctx, "postgres:16-alpine",
		tcPostgres.WithDatabase(testDbName),
		tcPostgres.WithUsername(testDbUser),
		tcPostgres.WithPassword(testDbPassword),
		tcPostgres.BasicWaitStrategies(),
	)
	if err != nil {
		log.Fatalf("start postgres: %v", err)
	}
	defer func() { _ = pgContainer.Terminate(ctx) }()

	dsn, err := pgContainer.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		log.Fatalf("postgres connection string: %v", err)
	}

	testDsn = dsn
	cfg := &conf.Config{Postgres: &conf.PostgresConfig{Dsn: dsn}}
	if err := ffmpegstorage.RunMigrations(cfg, slog.Default()); err != nil {
		log.Fatalf("run migrations: %v", err)
	}

	testDb, err = ffmpegstorage.NewGormDb(cfg)
	if err != nil {
		log.Fatalf("open db: %v", err)
	}
	testStorage = ffmpegstorage.NewFfmpegJobStorage(testDb)
	testObjects = ffmpegstorage.NewJobObjectStorage(testDb)

	os.Exit(m.Run())
}
