package functional_test

import (
	"context"
	"log"
	"log/slog"
	"os"
	"testing"

	"github.com/fikohc/memelo/youtube-service/conf"
	ytstorage "github.com/fikohc/memelo/youtube-service/storage"
	tcPostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"gorm.io/gorm"
)

const (
	testDbUser     = "youtube_test"
	testDbPassword = "youtube_test"
	testDbName     = "youtube_test"
)

var (
	testDb      *gorm.DB
	testDsn     string
	testStorage ytstorage.DownloadJobStorage
	testObjects ytstorage.JobObjectStorage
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
	if err := ytstorage.RunMigrations(cfg, slog.Default()); err != nil {
		log.Fatalf("run migrations: %v", err)
	}

	testDb, err = ytstorage.NewGormDb(cfg)
	if err != nil {
		log.Fatalf("open db: %v", err)
	}
	testStorage = ytstorage.NewDownloadJobStorage(testDb)
	testObjects = ytstorage.NewJobObjectStorage(testDb)

	os.Exit(m.Run())
}
