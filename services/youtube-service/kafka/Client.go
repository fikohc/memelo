package kafka

import (
	"fmt"
	"strings"

	"github.com/fikohc/memelo/youtube-service/conf"
	"github.com/twmb/franz-go/pkg/kgo"
)

// Headers set on every published record.
const (
	headerJobId       = "job_id"
	headerMessageType = "message_type"
)

// newClient creates a Kafka client for the configured brokers.
func newClient(cfg *conf.KafkaConfig, opts ...kgo.Opt) (*kgo.Client, error) {
	brokers := parseBrokers(cfg.Brokers)
	if len(brokers) == 0 {
		return nil, fmt.Errorf("kafka: no brokers configured")
	}
	cl, err := kgo.NewClient(append([]kgo.Opt{kgo.SeedBrokers(brokers...)}, opts...)...)
	if err != nil {
		return nil, fmt.Errorf("kafka: create client: %w", err)
	}
	return cl, nil
}

// parseBrokers splits a comma-separated broker list, dropping empty entries.
func parseBrokers(brokers string) []string {
	var out []string
	for _, b := range strings.Split(brokers, ",") {
		if b = strings.TrimSpace(b); b != "" {
			out = append(out, b)
		}
	}
	return out
}

func enabled(cfg *conf.Config) bool {
	return cfg.Kafka != nil && cfg.Kafka.Enabled
}
