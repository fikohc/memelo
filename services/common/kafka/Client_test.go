package kafka

import (
	"reflect"
	"testing"
)

func TestParseBrokers(t *testing.T) {
	got := ParseBrokers(" a:9092, ,b:9092,")
	if want := []string{"a:9092", "b:9092"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseBrokers = %v, want %v", got, want)
	}
}

func TestValidate(t *testing.T) {
	cases := []struct {
		name string
		cfg  *Config
		ok   bool
	}{
		{"nil", nil, false},
		{"no brokers", &Config{Brokers: " , "}, false},
		{"plain brokers", &Config{Brokers: "k:9092"}, true},
		{"sasl without password", &Config{Brokers: "k:9092", SaslMechanism: "plain", SaslUsername: "u"}, false},
		{"unknown sasl", &Config{Brokers: "k:9092", SaslMechanism: "gssapi", SaslUsername: "u", SaslPassword: "p"}, false},
		{"scram", &Config{Brokers: "k:9092", Tls: true, SaslMechanism: "SCRAM-SHA-512", SaslUsername: "u", SaslPassword: "p"}, true},
	}
	for _, c := range cases {
		if err := c.cfg.Validate(); (err == nil) != c.ok {
			t.Errorf("%s: Validate() = %v, want ok=%v", c.name, err, c.ok)
		}
	}
}

func TestNewClient_WithSasl(t *testing.T) {
	cl, err := NewClient(&Config{Brokers: "localhost:1", Tls: true, SaslMechanism: "plain", SaslUsername: "u", SaslPassword: "p"})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	cl.Close()
}
