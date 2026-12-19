package storage

import (
	"embed"
	"errors"
	"fmt"
	"log/slog"

	"github.com/fikohc/memelo/storage-service/conf"
	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/postgres"
	"github.com/golang-migrate/migrate/v4/source/iofs"
)

//go:embed pgmigrations/*.sql
var pgMigrationsFS embed.FS

// RunPostgresMigrations applies all pending golang-migrate migrations of the
// job tables embedded in this binary. It is invoked once at startup.
func RunPostgresMigrations(cfg *conf.Config) error {
	source, err := iofs.New(pgMigrationsFS, "pgmigrations")
	if err != nil {
		return fmt.Errorf("load embedded postgres migrations failed: %w", err)
	}

	m, err := migrate.NewWithSourceInstance("iofs", source, cfg.Postgres.Dsn)
	if err != nil {
		return fmt.Errorf("create postgres migrator failed: %w", err)
	}
	defer func() { _, _ = m.Close() }()
	if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return fmt.Errorf("run postgres migrations failed: %w", err)
	}

	slog.Info("postgres migrations applied")
	return nil
}
