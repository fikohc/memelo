package conf

import (
	"fmt"

	commonconfig "github.com/fikohc/memelo/common/config"
	"github.com/spf13/viper"
)

type YouTubeConfig struct {
	TempDir       string
	JobTtlSeconds int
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
	ApiKey                 string
	ApiHost                string
	VideoFormat            string
	MaxDuration            int
}

type KafkaConfig struct {
	// Enabled turns on the request consumer and the result publisher.
	Enabled bool
	// Brokers is a comma-separated list of seed brokers.
	Brokers string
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
	YouTube     *YouTubeConfig                   `mapstructure:"youtube"`
	Postgres    *PostgresConfig                  `mapstructure:"postgres"`
	Kafka       *KafkaConfig                     `mapstructure:"kafka"`
}

func NewConfig() (*Config, error) {
	cfg := &Config{}
	if err := viper.Unmarshal(cfg); err != nil {
		return nil, fmt.Errorf("error reading config: %w", err)
	}
	return cfg, nil
}
