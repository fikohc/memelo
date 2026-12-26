package conf

import (
	"fmt"
	"time"

	"github.com/google/uuid"

	commonconfig "github.com/fikohc/memelo/common/config"
	commonkafka "github.com/fikohc/memelo/common/kafka"
	"github.com/spf13/viper"
)

type StorageServiceConfig struct {
	Uri string
}

// AuthServiceConfig is auth-service, which keeps the users and their logins.
type AuthServiceConfig struct {
	Uri string
}

// AccountConfig names the public account: anonymous visitors search it, and
// every user sees it besides their own account. Nobody changes it here.
type AccountConfig struct {
	// Id is the public account; empty means the nil UUID.
	Id string
}

// PublicAccountId is the public account: account.Id, or the nil UUID when
// it isn't set.
func (c *Config) PublicAccountId() string {
	if c.Account == nil || c.Account.Id == "" {
		return uuid.Nil.String()
	}
	return c.Account.Id
}

// JwtConfig signs the upload tokens and the session tokens.
type JwtConfig struct {
	Secret string
	// SessionTtlHours is how long a login lasts; 0 means DefaultSessionTtlHours.
	SessionTtlHours int
}

const DefaultSessionTtlHours = 720

// SessionTtl is how long a login lasts.
func (j *JwtConfig) SessionTtl() time.Duration {
	if j.SessionTtlHours <= 0 {
		return DefaultSessionTtlHours * time.Hour
	}
	return time.Duration(j.SessionTtlHours) * time.Hour
}

type FrontendConfig struct {
	BaseUrl string
}

type PostgresConfig struct {
	Dsn string
}

// KafkaConfig is required: memes are created and their media replaced only
// over Kafka.
type KafkaConfig struct {
	commonkafka.Config `mapstructure:",squash"`

	// GroupId is the consumer group of the response topic.
	GroupId string
	// storage-service's request and response topics.
	StorageRequestTopic  string
	StorageResponseTopic string
}

// JobConfig tunes the meme jobs.
type JobConfig struct {
	MaxAttempts  int
	LeaseSeconds int
	// BackoffMs is the delay before the first retry; it doubles per attempt.
	BackoffMs int
	// DeadlineSeconds is how long a job may take in all before it fails.
	DeadlineSeconds int
	// UnsentSeconds re-sends a request still unsent after it; ResendSeconds
	// re-sends an unanswered one.
	UnsentSeconds  int
	ResendSeconds  int
	RetentionHours int
	TickMs         int
	Workers        int
}

type Config struct {
	Server         *commonconfig.ServerConfig       `mapstructure:"server"`
	Log            *commonconfig.LoggingConfig      `mapstructure:"log"`
	StorageService *StorageServiceConfig            `mapstructure:"storage-service"`
	AuthService    *AuthServiceConfig               `mapstructure:"auth-service"`
	Account        *AccountConfig                   `mapstructure:"account"`
	TempStorage    *commonconfig.MediaStorageConfig `mapstructure:"temp-storage"`
	Jwt            *JwtConfig                       `mapstructure:"jwt"`
	Frontend       *FrontendConfig                  `mapstructure:"frontend"`
	Postgres       *PostgresConfig                  `mapstructure:"postgres"`
	Kafka          *KafkaConfig                     `mapstructure:"kafka"`
	Job            *JobConfig                       `mapstructure:"job"`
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

// Validate checks the settings meme jobs and logins need.
func (c *Config) Validate() error {
	if c.AuthService == nil || c.AuthService.Uri == "" {
		return fmt.Errorf("auth-service.Uri is required: users log in through auth-service")
	}
	if c.Jwt == nil || c.Jwt.Secret == "" {
		return fmt.Errorf("jwt.Secret is required: it signs upload and session tokens")
	}
	if _, err := uuid.Parse(c.PublicAccountId()); err != nil {
		return fmt.Errorf("account.Id must be a UUID (the public account): %w", err)
	}
	if c.Postgres == nil || c.Postgres.Dsn == "" {
		return fmt.Errorf("postgres.Dsn is required: jobs are stored in Postgres")
	}
	if c.Kafka == nil {
		return fmt.Errorf("the kafka section is required")
	}
	if err := c.Kafka.Validate(); err != nil {
		return err
	}
	if c.Kafka.GroupId == "" || c.Kafka.StorageRequestTopic == "" || c.Kafka.StorageResponseTopic == "" {
		return fmt.Errorf("kafka: GroupId, StorageRequestTopic and StorageResponseTopic are required")
	}
	j := c.Job
	if j == nil {
		return fmt.Errorf("the job section is required")
	}
	if j.MaxAttempts < 1 || j.LeaseSeconds < 3 || j.BackoffMs <= 0 || j.DeadlineSeconds <= 0 || j.UnsentSeconds <= 0 ||
		j.ResendSeconds <= 0 || j.RetentionHours <= 0 || j.TickMs <= 0 || j.Workers < 1 {
		return fmt.Errorf("job: MaxAttempts and Workers must be at least 1, LeaseSeconds at least 3, the other settings positive")
	}
	return nil
}
