package storage

import (
	"embed"
	"errors"
	"fmt"
	"log/slog"

	"github.com/fikohc/memelo/webapp/conf"
	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/postgres"
	"github.com/golang-migrate/migrate/v4/source/iofs"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// RunMigrations applies all pending golang-migrate migrations embedded in
// this binary. It is invoked once at startup.
func RunMigrations(cfg *conf.Config, logger *slog.Logger) error {
	m, err := NewMigrator(cfg.Postgres.Dsn)
	if err != nil {
		return err
	}
	defer func() { _, _ = m.Close() }()
	if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return fmt.Errorf("run migrations failed: %w", err)
	}

	logger.Info("migrations applied")
	return nil
}

// NewMigrator is a migrator of the embedded migrations for the database at dsn.
func NewMigrator(dsn string) (*migrate.Migrate, error) {
	source, err := iofs.New(migrationsFS, "migrations")
	if err != nil {
		return nil, fmt.Errorf("load embedded migrations failed: %w", err)
	}
	m, err := migrate.NewWithSourceInstance("iofs", source, dsn)
	if err != nil {
		return nil, fmt.Errorf("create migrator failed: %w", err)
	}
	return m, nil
}
