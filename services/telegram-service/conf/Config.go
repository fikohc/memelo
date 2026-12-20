package conf

import (
	"fmt"

	commonconfig "github.com/fikohc/memelo/common/config"
	commonkafka "github.com/fikohc/memelo/common/kafka"
	"github.com/spf13/viper"
)

type TelegramConfig struct {
	Token string
	Debug bool
	// ServiceChatId is the private channel (-100…) videos are uploaded to
	// so inline results can reference them by Telegram file_id.
	ServiceChatId int64
	// Pacing of messages and edits (see service.BotSender); 0 is Telegram's
	// default: 1000 ms per chat, 3000 ms per group, 25 per second in all,
	// 5 retries of a request answered 429.
	ChatSendIntervalMs  int
	GroupSendIntervalMs int
	SendsPerSecond      int
	SendRetries         int
}

type MtprotoConfig struct {
	ApiId   int
	ApiHash string
}

type PostgresConfig struct {
	Dsn string
}

type InlineConfig struct {
	PageSize int
	// LargeMediaThresholdMb is the size above which uncached media is not
	// sent by URL but uploaded with priority (Telegram fetches URLs only up
	// to 20 MB). Defaults to 20 when unset.
	LargeMediaThresholdMb int64
}

type StorageServiceConfig struct {
	Uri string
}

type AuthServiceConfig struct {
	Uri string
}

type UserAccountConfig struct {
	StaticUuid string
}

type WebhookConfig struct {
	ExternalUrl string
}

// KafkaConfig is required: memes are created only over Kafka.
type KafkaConfig struct {
	commonkafka.Config `mapstructure:",squash"`

	// GroupId is the consumer group of the response topics.
	GroupId string
	// storage-service's and youtube-service's request and response topics.
	StorageRequestTopic  string
	StorageResponseTopic string
	YoutubeRequestTopic  string
	YoutubeResponseTopic string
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
	Webhook        *WebhookConfig                   `mapstructure:"webhook"`
	Telegram       *TelegramConfig                  `mapstructure:"telegram"`
	Mtproto        *MtprotoConfig                   `mapstructure:"mtproto"`
	Postgres       *PostgresConfig                  `mapstructure:"postgres"`
	Inline         *InlineConfig                    `mapstructure:"inline"`
	StorageService *StorageServiceConfig            `mapstructure:"storage-service"`
	AuthService    *AuthServiceConfig               `mapstructure:"auth-service"`
	UserAccount    *UserAccountConfig               `mapstructure:"user-account"`
	TempStorage    *commonconfig.MediaStorageConfig `mapstructure:"temp-storage"`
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

// Validate checks the settings meme jobs need.
func (c *Config) Validate() error {
	if c.Postgres == nil || c.Postgres.Dsn == "" {
		return fmt.Errorf("postgres.Dsn is required: jobs are stored in Postgres")
	}
	if c.Kafka == nil {
		return fmt.Errorf("the kafka section is required")
	}
	if err := c.Kafka.Validate(); err != nil {
		return err
	}
	k := c.Kafka
	if k.GroupId == "" || k.StorageRequestTopic == "" || k.StorageResponseTopic == "" || k.YoutubeRequestTopic == "" || k.YoutubeResponseTopic == "" {
		return fmt.Errorf("kafka: GroupId and all four topics are required")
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
