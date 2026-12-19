package conf

import (
	"fmt"

	commonconfig "github.com/fikohc/memelo/common/config"
	commonkafka "github.com/fikohc/memelo/common/kafka"
	"github.com/spf13/viper"
)

type FfmpegConfig struct {
	FfmpegBinary  string
	FfprobeBinary string
	CpuLimit      int
	ThreadsLimit  int
}

type JobConfig struct {
	// MaxConcurrentJobs caps how many jobs run ffmpeg at once in a pod; the
	// others keep their lease and wait for a slot.
	MaxConcurrentJobs int
	JobTtlSeconds     int
	// StartupJobLimit caps how many unfinished jobs a pod takes from the table
	// at startup and on each scheduler tick.
	StartupJobLimit int
	// LeaseSeconds is how long a job stays claimed by a pod without a heartbeat.
	LeaseSeconds int
	// JobTimeoutSeconds bounds one run of a job; a job that times out fails.
	JobTimeoutSeconds int
	// MaxAttempts caps how many times a job is run; a job past it fails.
	MaxAttempts            int
	CleanupIntervalSeconds int
}

// KafkaConfig is required: job requests arrive and results leave only over
// Kafka.
type KafkaConfig struct {
	commonkafka.Config `mapstructure:",squash"`
	// GroupId is the consumer group of the request topic consumer.
	GroupId       string
	RequestTopic  string
	ResponseTopic string
}

type PostgresConfig struct {
	Dsn string
}

type Config struct {
	Server      *commonconfig.ServerConfig       `mapstructure:"server"`
	Log         *commonconfig.LoggingConfig      `mapstructure:"log"`
	TempStorage *commonconfig.MediaStorageConfig `mapstructure:"temp-storage"`
	Ffmpeg      *FfmpegConfig                    `mapstructure:"ffmpeg"`
	Job         *JobConfig                       `mapstructure:"job"`
	Postgres    *PostgresConfig                  `mapstructure:"postgres"`
	Kafka       *KafkaConfig                     `mapstructure:"kafka"`
}

func NewConfig() (*Config, error) {
	cfg := &Config{}
	if err := viper.Unmarshal(cfg); err != nil {
		return nil, fmt.Errorf("error reading config: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}
	return cfg, nil
}

// Validate checks the Kafka section, without which no job can be received.
func (c *Config) Validate() error {
	if c.Kafka == nil {
		return fmt.Errorf("kafka section is required")
	}
	if err := c.Kafka.Config.Validate(); err != nil {
		return err
	}
	if c.Kafka.GroupId == "" || c.Kafka.RequestTopic == "" || c.Kafka.ResponseTopic == "" {
		return fmt.Errorf("kafka: GroupId, RequestTopic and ResponseTopic are required")
	}
	return nil
}
