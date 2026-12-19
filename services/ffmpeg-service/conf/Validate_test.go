package conf

import (
	"testing"

	commonkafka "github.com/fikohc/memelo/common/kafka"
)

func TestValidate_KafkaIsRequired(t *testing.T) {
	valid := KafkaConfig{
		Config:        commonkafka.Config{Brokers: "kafka:9092"},
		GroupId:       "group",
		RequestTopic:  "request",
		ResponseTopic: "response",
	}
	cases := map[string]func(*Config){
		"no kafka section": func(c *Config) { c.Kafka = nil },
		"no brokers":       func(c *Config) { c.Kafka.Brokers = "" },
		"no group":         func(c *Config) { c.Kafka.GroupId = "" },
		"no topic":         func(c *Config) { c.Kafka.ResponseTopic = "" },
	}
	for name, mutate := range cases {
		k := valid
		cfg := &Config{Kafka: &k}
		mutate(cfg)
		if err := cfg.Validate(); err == nil {
			t.Errorf("%s: Validate() = nil, want an error", name)
		}
	}
	k := valid
	if err := (&Config{Kafka: &k}).Validate(); err != nil {
		t.Fatalf("Validate() = %v, want ok", err)
	}
}
