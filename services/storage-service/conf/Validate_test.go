package conf

import (
	"testing"

	commonkafka "github.com/fikohc/memelo/common/kafka"
)

func validConfig() *Config {
	return &Config{
		Postgres:      &PostgresConfig{Dsn: "postgres://x"},
		Job:           &JobConfig{DeadlineSeconds: 60},
		FfmpegService: &FfmpegServiceConfig{RetentionSeconds: 120},
		Kafka: &KafkaConfig{
			Config:              commonkafka.Config{Brokers: "kafka:9092"},
			GroupId:             "storage-service",
			RequestTopic:        "storage.job.request",
			ResponseTopic:       "storage.job.response",
			FfmpegRequestTopic:  "ffmpeg.job.request",
			FfmpegResponseTopic: "ffmpeg.job.response",
		},
	}
}

func TestValidate(t *testing.T) {
	if err := validConfig().Validate(); err != nil {
		t.Fatalf("Validate() = %v, want ok", err)
	}
	cases := map[string]func(*Config){
		"no kafka section":         func(c *Config) { c.Kafka = nil },
		"no brokers":               func(c *Config) { c.Kafka.Brokers = "" },
		"no ffmpeg topic":          func(c *Config) { c.Kafka.FfmpegResponseTopic = "" },
		"sasl without password":    func(c *Config) { c.Kafka.SaslMechanism, c.Kafka.SaslUsername = "plain", "u" },
		"no postgres":              func(c *Config) { c.Postgres = nil },
		"retention below deadline": func(c *Config) { c.FfmpegService.RetentionSeconds = 30 },
		"unknown tagging provider": func(c *Config) { c.Tagging = &TaggingConfig{Provider: "other"} },
		"tagging threshold of 1":   func(c *Config) { c.Tagging = &TaggingConfig{Threshold: 1} },
		"too many questions":       func(c *Config) { c.Tagging = &TaggingConfig{MaxQuestions: 1001} },
	}
	for name, mutate := range cases {
		cfg := validConfig()
		mutate(cfg)
		if err := cfg.Validate(); err == nil {
			t.Errorf("%s: Validate() = nil, want an error", name)
		}
	}
}

func TestTaggingProvider(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
		want string
	}{
		{"defaults to gemini", Config{}, TaggingProviderGemini},
		{"follows the extractor provider", Config{ExtractorProvider: "openrouter"}, TaggingProviderOpenRouter},
		{"own provider wins", Config{ExtractorProvider: "openrouter", Tagging: &TaggingConfig{Provider: "gemini"}}, TaggingProviderGemini},
	}
	for _, tc := range cases {
		if got := tc.cfg.TaggingProvider(); got != tc.want {
			t.Errorf("%s: TaggingProvider() = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestTaggingDefaults(t *testing.T) {
	var c *TaggingConfig
	if c.ThresholdOrDefault() != DefaultTaggingThreshold || c.MaxTagsOrDefault() != DefaultTaggingMaxTags ||
		c.MaxQuestionsOrDefault() != DefaultTaggingMaxQuestions {
		t.Errorf("nil config defaults = %v %v %v", c.ThresholdOrDefault(), c.MaxTagsOrDefault(), c.MaxQuestionsOrDefault())
	}
	q, td, fd := c.QuestionTemplates()
	if q == "" || td == "" || fd == "" {
		t.Errorf("default templates are empty")
	}
}
