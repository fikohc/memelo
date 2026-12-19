package kafka

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/twmb/franz-go/pkg/kgo"
)

func TestClientLogger_WarnAndAboveOnly(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	l := newClientLogger()
	if got := l.Level(); got != kgo.LogLevelWarn {
		t.Fatalf("Level() = %v, want warn", got)
	}
	l.Log(kgo.LogLevelInfo, "metadata refreshed")
	l.Log(kgo.LogLevelWarn, "unable to open connection to broker", "addr", "10.7.96.7:9092")

	out := buf.String()
	if strings.Contains(out, "metadata refreshed") {
		t.Errorf("info record was written: %s", out)
	}
	if !strings.Contains(out, "unable to open connection") || !strings.Contains(out, "component=kafka-client") {
		t.Errorf("warn record missing or untagged: %s", out)
	}
}

func TestClientLogger_DefaultAboveWarn_StaysQuieter(t *testing.T) {
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&bytes.Buffer{}, &slog.HandlerOptions{Level: slog.LevelError})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	if got := newClientLogger().Level(); got != kgo.LogLevelError {
		t.Fatalf("Level() = %v, want error", got)
	}
}
