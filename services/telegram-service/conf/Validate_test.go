package conf

import (
	"strings"
	"testing"

	commonkafka "github.com/fikohc/memelo/common/kafka"
)

func validConfig() *Config {
	return &Config{
		Postgres: &PostgresConfig{Dsn: "postgres://x"},
		Kafka: &KafkaConfig{
			Config:               commonkafka.Config{Brokers: "kafka:9092"},
			GroupId:              "telegram-service",
			StorageRequestTopic:  "storage.job.request",
			StorageResponseTopic: "storage.job.response",
			YoutubeRequestTopic:  "youtube.download.request",
			YoutubeResponseTopic: "youtube.download.response",
		},
		Job: &JobConfig{
			MaxAttempts: 5, LeaseSeconds: 60, BackoffMs: 1000, DeadlineSeconds: 1800, UnsentSeconds: 30,
			ResendSeconds: 600, RetentionHours: 24, TickMs: 2000, Workers: 4,
		},
	}
}

func TestValidate(t *testing.T) {
	if err := validConfig().Validate(); err != nil {
		t.Fatalf("valid config: %v", err)
	}
	cases := map[string]struct {
		mutate func(*Config)
		want   string
	}{
		"no postgres":     {func(c *Config) { c.Postgres = nil }, "postgres"},
		"no kafka":        {func(c *Config) { c.Kafka = nil }, "kafka section"},
		"no brokers":      {func(c *Config) { c.Kafka.Brokers = "" }, "broker"},
		"no group":        {func(c *Config) { c.Kafka.GroupId = "" }, "GroupId"},
		"no topic":        {func(c *Config) { c.Kafka.YoutubeResponseTopic = "" }, "topics"},
		"no job":          {func(c *Config) { c.Job = nil }, "job section"},
		"no workers":      {func(c *Config) { c.Job.Workers = 0 }, "Workers"},
		"lease too short": {func(c *Config) { c.Job.LeaseSeconds = 1 }, "LeaseSeconds"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := validConfig()
			c.mutate(cfg)
			if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want it to mention %q", err, c.want)
			}
		})
	}
}
