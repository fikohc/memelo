package app

import (
	"testing"

	"github.com/fikohc/memelo/telegram-service/conf"
	"go.uber.org/fx"
)

// TestModule_GraphComplete checks that the service's dependency graph is
// complete without running any constructor.
func TestModule_GraphComplete(t *testing.T) {
	if err := fx.ValidateApp(fx.Supply(&conf.Config{}), Module(), KafkaTransport()); err != nil {
		t.Fatalf("fx graph: %v", err)
	}
}
