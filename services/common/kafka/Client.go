// Package kafka holds the Kafka client setup shared by the services that
// exchange job requests and results over Kafka.
//
// It is a module of its own, so the services that do not use Kafka do not
// depend on franz-go (and on the Go version it needs).
package kafka

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"strings"

	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/sasl"
	"github.com/twmb/franz-go/pkg/sasl/plain"
	"github.com/twmb/franz-go/pkg/sasl/scram"
	"google.golang.org/protobuf/proto"
)

// Headers set on every produced record.
const (
	HeaderJobId       = "job_id"
	HeaderMessageType = "message_type"
)

// SASL mechanisms of Config.SaslMechanism.
const (
	SaslPlain       = "plain"
	SaslScramSha256 = "scram-sha-256"
	SaslScramSha512 = "scram-sha-512"
)

// Config is the connection part of a service's Kafka configuration.
type Config struct {
	// Brokers is a comma-separated list of seed brokers.
	Brokers string
	// Tls connects to the brokers over TLS, with the system root CAs.
	Tls bool
	// SaslMechanism is empty (no authentication), plain, scram-sha-256 or
	// scram-sha-512.
	SaslMechanism string
	SaslUsername  string
	SaslPassword  string
}

// Validate checks that the brokers are set and the SASL settings are usable.
func (c *Config) Validate() error {
	if c == nil || len(ParseBrokers(c.Brokers)) == 0 {
		return errors.New("kafka: no brokers configured")
	}
	if _, err := c.saslMechanism(); err != nil {
		return err
	}
	return nil
}

func (c *Config) saslMechanism() (sasl.Mechanism, error) {
	mechanism := strings.ToLower(strings.TrimSpace(c.SaslMechanism))
	if mechanism == "" {
		return nil, nil
	}
	if c.SaslUsername == "" || c.SaslPassword == "" {
		return nil, fmt.Errorf("kafka: sasl %s needs a username and a password", mechanism)
	}
	switch mechanism {
	case SaslPlain:
		return plain.Auth{User: c.SaslUsername, Pass: c.SaslPassword}.AsMechanism(), nil
	case SaslScramSha256:
		return scram.Auth{User: c.SaslUsername, Pass: c.SaslPassword}.AsSha256Mechanism(), nil
	case SaslScramSha512:
		return scram.Auth{User: c.SaslUsername, Pass: c.SaslPassword}.AsSha512Mechanism(), nil
	default:
		return nil, fmt.Errorf("kafka: unknown sasl mechanism %q", c.SaslMechanism)
	}
}

// NewClient creates a client for the configured brokers, with TLS and SASL
// when configured. Topics missing on the brokers are created on first produce
// when the brokers allow it; without the option the client never asks.
func NewClient(cfg *Config, opts ...kgo.Opt) (*kgo.Client, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	base := []kgo.Opt{
		kgo.SeedBrokers(ParseBrokers(cfg.Brokers)...),
		kgo.AllowAutoTopicCreation(),
		kgo.WithLogger(newClientLogger()),
	}
	if cfg.Tls {
		base = append(base, kgo.DialTLSConfig(&tls.Config{MinVersion: tls.VersionTLS12}))
	}
	mechanism, _ := cfg.saslMechanism()
	if mechanism != nil {
		base = append(base, kgo.SASL(mechanism))
	}
	cl, err := kgo.NewClient(append(base, opts...)...)
	if err != nil {
		return nil, fmt.Errorf("kafka: create client: %w", err)
	}
	return cl, nil
}

// ParseBrokers splits a comma-separated broker list, dropping empty entries.
func ParseBrokers(brokers string) []string {
	var out []string
	for _, b := range strings.Split(brokers, ",") {
		if b = strings.TrimSpace(b); b != "" {
			out = append(out, b)
		}
	}
	return out
}

// Record builds a record of msg keyed by key, with the job id and message
// type headers.
func Record(topic string, key string, msg proto.Message) (*kgo.Record, error) {
	value, err := proto.Marshal(msg)
	if err != nil {
		return nil, fmt.Errorf("kafka: marshal %s: %w", msg.ProtoReflect().Descriptor().FullName(), err)
	}
	return &kgo.Record{
		Topic: topic,
		Key:   []byte(key),
		Value: value,
		Headers: []kgo.RecordHeader{
			{Key: HeaderJobId, Value: []byte(key)},
			{Key: HeaderMessageType, Value: []byte(msg.ProtoReflect().Descriptor().FullName())},
		},
	}, nil
}

// Produce sends msg keyed by key and waits until the brokers acknowledged it.
func Produce(ctx context.Context, cl *kgo.Client, topic string, key string, msg proto.Message) error {
	rec, err := Record(topic, key, msg)
	if err != nil {
		return err
	}
	if err := cl.ProduceSync(ctx, rec).FirstErr(); err != nil {
		return fmt.Errorf("kafka: produce to %s: %w", topic, err)
	}
	return nil
}
