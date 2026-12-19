package kafka

import (
	"context"
	"log/slog"

	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/plugin/kslog"
)

// clientLogLevel is the least severe franz-go log written. Connection,
// authentication and group errors are warnings or errors; info and debug
// would log every metadata refresh and fetch.
const clientLogLevel = slog.LevelWarn

// newClientLogger writes franz-go's own logs to the default slog logger, so
// failures the client retries internally (an unreachable broker, a failed
// SASL handshake, a group that can't be joined) show up in service logs.
func newClientLogger() kgo.Logger {
	h := minLevelHandler{Handler: slog.Default().Handler(), min: clientLogLevel}
	return kslog.New(slog.New(h).With("component", "kafka-client"))
}

// minLevelHandler drops records below min. kslog takes the client's log level
// from Enabled, so franz-go doesn't even build the dropped records.
type minLevelHandler struct {
	slog.Handler

	min slog.Level
}

func (h minLevelHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return level >= h.min && h.Handler.Enabled(ctx, level)
}

func (h minLevelHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return minLevelHandler{Handler: h.Handler.WithAttrs(attrs), min: h.min}
}

func (h minLevelHandler) WithGroup(name string) slog.Handler {
	return minLevelHandler{Handler: h.Handler.WithGroup(name), min: h.min}
}
