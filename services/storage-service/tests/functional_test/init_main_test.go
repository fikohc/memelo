package functional_test

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"os"
	"testing"

	commonconfig "github.com/fikohc/memelo/common/config"
	"github.com/fikohc/memelo/storage-service/conf"
	"github.com/fikohc/memelo/storage-service/service/job"
	"github.com/fikohc/memelo/storage-service/storage"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	tcMinio "github.com/testcontainers/testcontainers-go/modules/minio"
	tcPostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

const (
	testMediaBucket = "test-media"
	testTempBucket  = "test-temp"
	// testParadeDbImage has pg_search and pgvector, which the migrations need.
	testParadeDbImage = "paradedb/paradedb:0.28.4-pg17"
)

var (
	testFfmpeg      = &localFfmpegSender{}
	testReplies     = &recordingPublisher{}
	testMusic       = &MockMusicRecognizer{}
	testTagger      = &MockLlmTagger{}
	testJobs        storage.JobStorage
	testMetadata    storage.MetadataStorageService
	testTextEmb     *storage.TextEmbeddingStorageImpl
	testObjects     storage.JobObjectStorage
	testEngine      job.Engine
	testDb          *sql.DB
	testAddr        string
	testStop        func()
	testMockEx      *MockLlmExtractor
	testMockEmb     *MockEmbeddingExtractor
	testMinioClient *minio.Client
	testCfg         *conf.Config
)

func TestMain(m *testing.M) {
	ctx := context.Background()

	// Start MinIO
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
		Creds:  credentials.NewStaticV4(minioContainer.Username, minioContainer.Password, ""),
		Secure: false,
	})
	if err != nil {
		log.Fatalf("create minio client: %v", err)
	}

	// Start Postgres (ParadeDB: job tables and the Postgres metadata backend)
	pgContainer, err := tcPostgres.Run(ctx, testParadeDbImage,
		tcPostgres.WithDatabase("storage"),
		tcPostgres.WithUsername("storage"),
		tcPostgres.WithPassword("storage"),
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

	cfg := buildTestConfig(minioEndpoint, minioContainer.Username, minioContainer.Password)
	cfg.Postgres = &conf.PostgresConfig{Dsn: pgDsn}
	testCfg = cfg

	testMockEx = &MockLlmExtractor{}
	testMockEmb = &MockEmbeddingExtractor{}

	testAddr, testStop, err = startTestServer(cfg, testMockEx, testMockEmb)
	if err != nil {
		log.Fatalf("start test server: %v", err)
	}
	defer testStop()

	os.Exit(m.Run())
}

func buildTestConfig(minioEndpoint, minioUser, minioPass string) *conf.Config {
	storageConfig := func(bucket string) *commonconfig.MediaStorageConfig {
		return &commonconfig.MediaStorageConfig{
			Endpoint:  minioEndpoint,
			AccessKey: minioUser,
			SecretKey: minioPass,
			Bucket:    bucket,
			Secure:    false,
		}
	}

	return &conf.Config{
		Server: &commonconfig.ServerConfig{ListenAddress: ":0"},
		Log:    &commonconfig.LoggingConfig{Level: "warn"},
		Search: &conf.SearchConfig{
			SemanticDuplicateThreshold:        0.95,
			PercentageDuplicatePartsThreshold: 0.7,
			SemanticTextSearchThreshold:       0.7,
		},
		Extracting: &conf.CommonExtractingConfig{
			EmbeddingDimensions:   mockEmbeddingDimensions,
			VideoSliceIntervalSec: 15,
		},
		MediaStorage:   storageConfig(testMediaBucket),
		TempStorage:    storageConfig(testTempBucket),
		ImageConverter: &conf.ImageConverterConfig{ThumbSize: 360, OriginalMaxSize: 4096},
		Extractor:      &conf.ExtractorConfig{},
		Embedder:       &conf.EmbedderConfig{},
		FfmpegService:  &conf.FfmpegServiceConfig{RetentionSeconds: 3600},
		Job: &conf.JobConfig{
			MaxConcurrentJobs:        4,
			LeaseSeconds:             30,
			MaxAttempts:              2,
			RetryBackoffSeconds:      1,
			DeadlineSeconds:          600,
			RequestTimeoutSeconds:    60,
			MaxRequestSends:          2,
			MaxRequestAttempts:       2,
			SchedulerIntervalSeconds: 1,
			ClaimLimit:               20,
			TtlSeconds:               3600,
			ActionMaxInFlight:        testActionWindow,
		},
	}
}

// resetState clears the metadata store and S3 buckets between tests.
func resetState(t *testing.T) {
	t.Helper()
	ctx := context.Background()

	if _, err := testDb.ExecContext(ctx, "TRUNCATE meme CASCADE"); err != nil {
		t.Logf("truncate meme: %v", err)
	}
	for _, bucket := range []string{testMediaBucket, testTempBucket} {
		if err := clearBucket(ctx, testMinioClient, bucket); err != nil {
			t.Logf("clearBucket %s: %v", bucket, err)
		}
	}

	testMockEx.Reset()
	testMockEmb.Reset()
	testFfmpeg.Reset()
	testReplies.Reset()
	testMusic.Reset()
	testTagger.Reset()
	if _, err := testDb.ExecContext(ctx, "DELETE FROM tag"); err != nil {
		t.Logf("clear tags: %v", err)
	}
}

// testClient returns a ready-to-use TestClient pointed at the running test server.
func testClient() *TestClient {
	return NewTestClient(testAddr)
}

// accountID returns a deterministic test account ID string.
// suffix must be in hex alphabet

func accountID(suffix string) string {
	return fmt.Sprintf("00000000-0000-0000-0000-%s", fmt.Sprintf("%012s", suffix))
}
