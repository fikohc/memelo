package conf

import (
	"fmt"

	elasticsearch8 "github.com/elastic/go-elasticsearch/v8"
	commonconfig "github.com/fikohc/memelo/common/config"
	"github.com/spf13/viper"

	commonkafka "github.com/fikohc/memelo/common/kafka"
)

type CommonExtractingConfig struct {
	EmbeddingDimensions   int `mapstructure:"embedding-dimensions"`
	VideoSliceIntervalSec int `mapstructure:"video-slice-interval-sec"`
}

type SearchConfig struct {
	SemanticDuplicateThreshold        float64
	PercentageDuplicatePartsThreshold float64
	SemanticTextSearchThreshold       float64
	Fuzziness                         string
}

type MetadataDbConfig struct {
	Elastic                *elasticsearch8.Config
	Index                  string
	EmbeddingMatchTreshold float64
}

type ImageConverterConfig struct {
	OriginalMaxSize int
	ThumbSize       int
}

type MediaEmbedderConfig struct {
	ApiEndpoint string
	ApiLocation string
	ProjectName string
	Model       string
}

type ImageOcrConfig struct {
	ApiEndpoint string
}

type AudioSttConfig struct {
	ApiEndpoint   string
	ApiLocation   string
	ProjectName   string
	Recognizer    string
	Model         string
	LanguageCodes []string
}

// FfmpegServiceConfig configures the requests to ffmpeg-service, sent over
// Kafka.
type FfmpegServiceConfig struct {
	// RetentionSeconds is how long ffmpeg-service keeps the outputs of a
	// job's requests; it must exceed job.DeadlineSeconds.
	RetentionSeconds int
}

type GeminiExtractorConfig struct {
	ApiKey                      string `mapstructure:"apikey"`
	ApiEndpoint                 string `mapstructure:"apiendpoint"`
	ModelAudio                  string `mapstructure:"model-audio"`
	ModelVideo                  string `mapstructure:"model-video"`
	ModelImage                  string `mapstructure:"model-image"`
	ImageExtractPrompt          string `mapstructure:"image-extract-prompt"`
	VideoExtractPrompt          string `mapstructure:"video-extract-prompt"`
	AudioExtractPrompt          string `mapstructure:"audio-extract-prompt"`
	CombinePrompt               string `mapstructure:"combine-prompt"`
	DuplicatePrompt             string `mapstructure:"duplicate-prompt"`
	OutputToolDescription       string `mapstructure:"output-tool-description"`
	OutputToolTranscriptionDesc string `mapstructure:"output-tool-transcription-desc"`
	OutputToolOnScreenTextDesc  string `mapstructure:"output-tool-on-screen-text-desc"`
	OutputToolAudioTrackDesc    string `mapstructure:"output-tool-audio-track-desc"`
	OutputToolCaptionDesc       string `mapstructure:"output-tool-caption-desc"`
	OutputToolHasMusicDesc      string `mapstructure:"output-tool-has-music-desc"`
}

// AuddConfig configures music recognition by AudD (https://docs.audd.io).
// Without an ApiToken music recognition is off.
type AuddConfig struct {
	ApiToken string `mapstructure:"api-token"`
	// Return is the comma-separated metadata sources AudD adds to a match,
	// e.g. "spotify,apple_music"; empty adds none.
	Return string `mapstructure:"return"`
	// MaxSlices caps the video slices with music sent to AudD, picked evenly
	// spaced; 0 means 2.
	MaxSlices int `mapstructure:"max-slices"`
}

// SlicesLimit is MaxSlices or its default.
func (c *AuddConfig) SlicesLimit() int {
	if c == nil || c.MaxSlices <= 0 {
		return 2
	}
	return c.MaxSlices
}

type GeminiEmbeddingConfig struct {
	ApiKey      string `mapstructure:"apikey"`
	ApiEndpoint string `mapstructure:"apiendpoint"`
	Model       string `mapstructure:"model"`
}

type OpenRouterExtractorConfig struct {
	ApiKey                      string `mapstructure:"apikey"`
	ModelAudio                  string `mapstructure:"model-audio"`
	ModelVideo                  string `mapstructure:"model-video"`
	ModelImage                  string `mapstructure:"model-image"`
	ImageExtractPrompt          string `mapstructure:"image-extract-prompt"`
	VideoExtractPrompt          string `mapstructure:"video-extract-prompt"`
	AudioExtractPrompt          string `mapstructure:"audio-extract-prompt"`
	CombinePrompt               string `mapstructure:"combine-prompt"`
	DuplicatePrompt             string `mapstructure:"duplicate-prompt"`
	OutputToolDescription       string `mapstructure:"output-tool-description"`
	OutputToolTranscriptionDesc string `mapstructure:"output-tool-transcription-desc"`
	OutputToolOnScreenTextDesc  string `mapstructure:"output-tool-on-screen-text-desc"`
	OutputToolAudioTrackDesc    string `mapstructure:"output-tool-audio-track-desc"`
	OutputToolCaptionDesc       string `mapstructure:"output-tool-caption-desc"`
	OutputToolHasMusicDesc      string `mapstructure:"output-tool-has-music-desc"`
}

type OpenRouterEmbeddingConfig struct {
	ApiKey string `mapstructure:"apikey"`
	Model  string `mapstructure:"model"`
}

type PostgresConfig struct {
	Dsn string
}

type JobConfig struct {
	// MaxConcurrentJobs caps how many jobs run their states at once in a pod.
	MaxConcurrentJobs int
	// LeaseSeconds is how long a job stays claimed by a pod without a heartbeat.
	LeaseSeconds int
	// MaxAttempts caps the failed runs of one status; a job past it fails.
	MaxAttempts int
	// RetryBackoffSeconds is the delay before a failed status is run again,
	// doubled on every attempt.
	RetryBackoffSeconds int
	// DeadlineSeconds bounds a media job from submit to finish; an overdue
	// job fails. Recompute batches have no deadline.
	DeadlineSeconds int
	// RequestTimeoutSeconds is how long a request to another service may go
	// unanswered before it is sent again.
	RequestTimeoutSeconds int
	// MaxRequestSends caps the sends of one request; past it the request
	// counts as failed.
	MaxRequestSends int
	// MaxRequestAttempts caps the attempts of one request, each with a new
	// id, after failed responses; past it the job fails.
	MaxRequestAttempts int
	// SchedulerIntervalSeconds is the period of the job scheduler.
	SchedulerIntervalSeconds int
	// ClaimLimit caps the jobs a scheduler tick takes per kind of work.
	ClaimLimit int
	// TtlSeconds is how long finished jobs are kept.
	TtlSeconds int
}

// KafkaConfig is required: jobs are submitted and answered, and ffmpeg-service
// is called, only over Kafka.
type KafkaConfig struct {
	commonkafka.Config `mapstructure:",squash"`

	// GroupId is the consumer group of the request and response topics.
	GroupId string
	// RequestTopic and ResponseTopic carry job requests and results.
	RequestTopic  string
	ResponseTopic string
	// FfmpegRequestTopic and FfmpegResponseTopic are ffmpeg-service's topics.
	FfmpegRequestTopic  string
	FfmpegResponseTopic string
}

type Config struct {
	Server              *commonconfig.ServerConfig       `mapstructure:"server"`
	Log                 *commonconfig.LoggingConfig      `mapstructure:"log"`
	Search              *SearchConfig                    `mapstructure:"search"`
	Extracting          *CommonExtractingConfig          `mapstructure:"extracting"`
	MediaStorage        *commonconfig.MediaStorageConfig `mapstructure:"media-storage"`
	TempStorage         *commonconfig.MediaStorageConfig `mapstructure:"temp-storage"`
	MetadataDb          *MetadataDbConfig                `mapstructure:"metadata-db"`
	ImageConverter      *ImageConverterConfig            `mapstructure:"image-converter"`
	FfmpegService       *FfmpegServiceConfig             `mapstructure:"ffmpeg-service"`
	GeminiExtractor     *GeminiExtractorConfig           `mapstructure:"gemini-extractor"`
	GeminiEmbedding     *GeminiEmbeddingConfig           `mapstructure:"gemini-embedding"`
	ExtractorProvider   string                           `mapstructure:"extractor-provider"`
	EmbedderProvider    string                           `mapstructure:"embedder-provider"`
	OpenRouterExtractor *OpenRouterExtractorConfig       `mapstructure:"openrouter-extractor"`
	OpenRouterEmbedding *OpenRouterEmbeddingConfig       `mapstructure:"openrouter-embedding"`
	Audd                *AuddConfig                      `mapstructure:"audd"`
	Postgres            *PostgresConfig                  `mapstructure:"postgres"`
	Job                 *JobConfig                       `mapstructure:"job"`
	Kafka               *KafkaConfig                     `mapstructure:"kafka"`
}

func NewConfig() (*Config, error) {
	cfg := &Config{}
	if err := viper.Unmarshal(cfg); err != nil {
		return nil, fmt.Errorf("error reading config: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// Validate checks settings that depend on each other.
func (c *Config) Validate() error {
	if c.Postgres == nil || c.Postgres.Dsn == "" {
		return fmt.Errorf("postgres.Dsn is required: jobs are stored in Postgres")
	}
	if c.Job == nil {
		return fmt.Errorf("the job section is required")
	}
	if c.FfmpegService == nil {
		return fmt.Errorf("the ffmpeg-service section is required")
	}
	if c.Kafka == nil {
		return fmt.Errorf("the kafka section is required")
	}
	if err := c.Kafka.Validate(); err != nil {
		return err
	}
	k := c.Kafka
	if k.GroupId == "" || k.RequestTopic == "" || k.ResponseTopic == "" || k.FfmpegRequestTopic == "" || k.FfmpegResponseTopic == "" {
		return fmt.Errorf("kafka: GroupId and all four topics are required")
	}
	if c.FfmpegService.RetentionSeconds <= c.Job.DeadlineSeconds {
		return fmt.Errorf("ffmpeg-service.RetentionSeconds (%d) must exceed job.DeadlineSeconds (%d): "+
			"ffmpeg outputs must outlive the jobs that read them", c.FfmpegService.RetentionSeconds, c.Job.DeadlineSeconds)
	}
	return nil
}
