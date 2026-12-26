package conf

import (
	"testing"

	commonkafka "github.com/fikohc/memelo/common/kafka"
)

func validConfig() *Config {
	return &Config{
		AuthService: &AuthServiceConfig{Uri: "http://auth-service:7006"},
		Jwt:         &JwtConfig{Secret: "secret"},
		Account:     &AccountConfig{Id: "00000000-0000-0000-0000-000000000000"},
		Postgres:    &PostgresConfig{Dsn: "postgres://x"},
		Kafka: &KafkaConfig{
			Config:               commonkafka.Config{Brokers: "kafka:9092"},
			GroupId:              "webapp-service",
			StorageRequestTopic:  "storage.job.request",
			StorageResponseTopic: "storage.job.response",
		},
		Job: &JobConfig{MaxAttempts: 5, LeaseSeconds: 60, BackoffMs: 2000, DeadlineSeconds: 1800,
			UnsentSeconds: 30, ResendSeconds: 600, RetentionHours: 24, TickMs: 2000, Workers: 8},
	}
}

func TestValidate(t *testing.T) {
	if err := validConfig().Validate(); err != nil {
		t.Fatalf("valid config: %v", err)
	}
	cases := map[string]func(*Config){
		"no auth":      func(c *Config) { c.AuthService = nil },
		"no auth uri":  func(c *Config) { c.AuthService.Uri = "" },
		"no jwt":       func(c *Config) { c.Jwt = nil },
		"no secret":    func(c *Config) { c.Jwt.Secret = "" },
		"bad account":  func(c *Config) { c.Account.Id = "public" },
		"no postgres":  func(c *Config) { c.Postgres = nil },
		"no dsn":       func(c *Config) { c.Postgres.Dsn = "" },
		"no kafka":     func(c *Config) { c.Kafka = nil },
		"no brokers":   func(c *Config) { c.Kafka.Brokers = "" },
		"no group":     func(c *Config) { c.Kafka.GroupId = "" },
		"no res topic": func(c *Config) { c.Kafka.StorageResponseTopic = "" },
		"no job":       func(c *Config) { c.Job = nil },
		"short lease":  func(c *Config) { c.Job.LeaseSeconds = 2 },
		"no workers":   func(c *Config) { c.Job.Workers = 0 },
	}
	for name, mutate := range map[string]func(*Config){
		"no account":       func(c *Config) { c.Account = nil },
		"empty account id": func(c *Config) { c.Account.Id = "" },
	} {
		c := validConfig()
		mutate(c)
		if err := c.Validate(); err != nil || c.PublicAccountId() != "00000000-0000-0000-0000-000000000000" {
			t.Errorf("%s: err = %v, public account = %q; want the nil UUID", name, err, c.PublicAccountId())
		}
	}
	for name, mutate := range cases {
		c := validConfig()
		mutate(c)
		if err := c.Validate(); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}
