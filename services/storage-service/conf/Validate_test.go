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
	}
	for name, mutate := range cases {
		cfg := validConfig()
		mutate(cfg)
		if err := cfg.Validate(); err == nil {
			t.Errorf("%s: Validate() = nil, want an error", name)
		}
	}
}
