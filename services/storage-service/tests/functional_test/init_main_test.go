package functional_test

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"os"
	"testing"

	elasticsearch8 "github.com/elastic/go-elasticsearch/v8"
	commonconfig "github.com/fikohc/memelo/common/config"
	"github.com/fikohc/memelo/storage-service/conf"
	"github.com/fikohc/memelo/storage-service/service/job"
	"github.com/fikohc/memelo/storage-service/storage"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/testcontainers/testcontainers-go"
	tcElastic "github.com/testcontainers/testcontainers-go/modules/elasticsearch"
	tcMinio "github.com/testcontainers/testcontainers-go/modules/minio"
	tcPostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

const (
	testMediaBucket     = "test-media"
	testTempBucket      = "test-temp"
	testEsMetadataIndex = "metadata-db-test"
	// testParadeDbImage has pg_search and pgvector, which the migrations need.
	testParadeDbImage = "paradedb/paradedb:0.28.4-pg17"
)

// testMetadataBackend is the metadata backend under test: TEST_METADATA_BACKEND
// (elastic | postgres), postgres by default. Run the suite once per backend
// while both exist. TEST_ES_IMAGE overrides the Elasticsearch image, e.g. a
// 9.x one, which leaves vectors out of _source by default.
var testMetadataBackend = func() string {
	if b := os.Getenv("TEST_METADATA_BACKEND"); b != "" {
		return b
	}
	return conf.MetadataBackendPostgres
}()

var (
	testFfmpeg      = &localFfmpegSender{}
	testReplies     = &recordingPublisher{}
	testMusic       = &MockMusicRecognizer{}
	testTagger      = &MockLlmTagger{}
	testJobs        storage.JobStorage
	testMetadata    storage.MetadataStorageService
	testObjects     storage.JobObjectStorage
	testEngine      job.Engine
	testDb          *sql.DB
	testAddr        string
	testStop        func()
	testMockEx      *MockLlmExtractor
	testMockEmb     *MockEmbeddingExtractor
	testEsClient    *elasticsearch8.Client
	testMinioClient *minio.Client
	testCfg         *conf.Config
)

func TestMain(m *testing.M) {
	ctx := context.Background()

	// Start Elasticsearch, only for its backend
	var esAddress string
	if testMetadataBackend == conf.MetadataBackendElastic {
		esImage := os.Getenv("TEST_ES_IMAGE")
		if esImage == "" {
			esImage = "docker.elastic.co/elasticsearch/elasticsearch:8.16.2"
		}
		esContainer, err := tcElastic.Run(ctx, esImage,
			testcontainers.WithEnv(map[string]string{
				"xpack.security.enabled": "false",
			}),
		)
		if err != nil {
			log.Fatalf("start elasticsearch: %v", err)
		}
		defer func() { _ = esContainer.Terminate(ctx) }()

		esAddress = esContainer.Settings.Address

		testEsClient, err = elasticsearch8.NewClient(elasticsearch8.Config{
			Addresses: []string{esAddress},
		})
		if err != nil {
			log.Fatalf("create es client: %v", err)
		}
	}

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

	cfg := buildTestConfig(esAddress, minioEndpoint, minioContainer.Username, minioContainer.Password)
	cfg.Postgres = &conf.PostgresConfig{Dsn: pgDsn}
	cfg.MetadataDb.Backend = testMetadataBackend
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

func buildTestConfig(esAddr, minioEndpoint, minioUser, minioPass string) *conf.Config {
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
			Fuzziness:                         "AUTO",
		},
		Extracting: &conf.CommonExtractingConfig{
			EmbeddingDimensions:   mockEmbeddingDimensions,
			VideoSliceIntervalSec: 15,
		},
		MetadataDb: &conf.MetadataDbConfig{
			Elastic:                &elasticsearch8.Config{Addresses: []string{esAddr}},
			Index:                  testEsMetadataIndex,
			EmbeddingMatchTreshold: 0.9,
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

	if testMetadataBackend == conf.MetadataBackendElastic {
		if err := clearElastic(ctx, testEsClient, testEsMetadataIndex); err != nil {
			t.Logf("clearElastic: %v", err)
		}
	} else if _, err := testDb.ExecContext(ctx, "TRUNCATE meme CASCADE"); err != nil {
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
