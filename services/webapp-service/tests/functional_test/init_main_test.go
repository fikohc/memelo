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
	commonstorage "github.com/fikohc/memelo/common/storage"
	"github.com/fikohc/memelo/webapp/app"
	"github.com/fikohc/memelo/webapp/conf"
	"github.com/fikohc/memelo/webapp/service"
	"github.com/fikohc/memelo/webapp/service/job"
	webstorage "github.com/fikohc/memelo/webapp/storage"
	"github.com/google/uuid"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	tcMinio "github.com/testcontainers/testcontainers-go/modules/minio"
	tcPostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"go.uber.org/fx"
)

const (
	testTempBucket = "test-temp"
	testJwtSecret  = "test-secret"
	// testAccount is the public account.
	testAccount = "00000000-0000-0000-0000-000000000000"
)

// testUser submits the jobs, in an account of their own.
var testUser = service.Principal{
	UserId:    uuid.MustParse("11111111-1111-1111-1111-111111111111"),
	AccountId: uuid.MustParse("aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"),
	Username:  "tester",
}

var (
	testStorage     = &fakeStorage{}
	testProxy       = &fakeProxy{}
	testJobs        webstorage.JobStorage
	testEngine      job.Engine
	testMemeJobs    service.MemeJobService
	testDb          *sql.DB
	testMinioClient *minio.Client
	testCfg         *conf.Config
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
		tcPostgres.WithDatabase("webapp"),
		tcPostgres.WithUsername("webapp"),
		tcPostgres.WithPassword("webapp"),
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

	testCfg = &conf.Config{
		Log:      &commonconfig.LoggingConfig{Level: "warn"},
		Postgres: &conf.PostgresConfig{Dsn: pgDsn},
		Account:  &conf.AccountConfig{Id: testAccount},
		Jwt:      &conf.JwtConfig{Secret: testJwtSecret},
		// Not connected: the job tests don't log in.
		AuthService: &conf.AuthServiceConfig{Uri: "http://unused:7006"},
		TempStorage: &commonconfig.MediaStorageConfig{
			Endpoint: minioEndpoint, AccessKey: minioContainer.Username, SecretKey: minioContainer.Password, Bucket: testTempBucket,
		},
		// Not connected: the tests replace the Kafka transport.
		Kafka: &conf.KafkaConfig{
			Config: commonkafka.Config{Brokers: "unused:9092"}, GroupId: "webapp-service",
			StorageRequestTopic: "s.req", StorageResponseTopic: "s.res",
		},
		Job: &conf.JobConfig{
			MaxAttempts: 3, LeaseSeconds: 5, BackoffMs: 50, DeadlineSeconds: 1800,
			UnsentSeconds: 1, ResendSeconds: 1, RetentionHours: 24, TickMs: 100, Workers: 8,
		},
	}
	if err := testCfg.Validate(); err != nil {
		log.Fatalf("test config: %v", err)
	}

	stop, err := startApp(testCfg)
	if err != nil {
		log.Fatalf("start app: %v", err)
	}
	code := m.Run()
	stop()
	os.Exit(code)
}

// startApp runs the job engine and the job service with the real job
// storage, Postgres and MinIO; storage-service (Kafka and gRPC) is a fake.
func startApp(cfg *conf.Config) (func(), error) {
	fxapp := fx.New(
		fx.NopLogger,
		fx.Supply(cfg),
		fx.Supply(cfg.TempStorage),
		fx.Provide(commonstorage.NewS3OperationsAdapter),
		fx.Provide(webstorage.NewGormDb),
		fx.Invoke(func(cfg *conf.Config) error {
			return webstorage.RunMigrations(cfg, slog.With("service", "Migrator"))
		}),
		app.JobModule(),
		fx.Provide(func() job.RequestSender { return testStorage }),
		fx.Provide(func() service.StorageProxy { return testProxy }),
		fx.Provide(service.NewUploadService),
		fx.Provide(service.NewAccounts),
		fx.Provide(service.NewMemeJobService),
		fx.Populate(&testJobs, &testEngine, &testMemeJobs),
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
