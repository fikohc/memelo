package app

import (
	"embed"
	"testing"

	commonconfig "github.com/fikohc/memelo/common/config"
	"github.com/fikohc/memelo/webapp/conf"
	"go.uber.org/fx"
)

// The production graph (service, jobs, Kafka transport) is complete; no
// constructor runs.
func TestGraphIsComplete(t *testing.T) {
	cfg := &conf.Config{Server: &commonconfig.ServerConfig{}, Job: &conf.JobConfig{}}
	if err := fx.ValidateApp(fx.Supply(cfg), fx.Supply(embed.FS{}), Module(), KafkaTransport()); err != nil {
		t.Fatal(err)
	}
}
