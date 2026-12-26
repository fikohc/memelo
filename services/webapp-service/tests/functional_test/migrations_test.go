package functional_test

import (
	"database/sql"
	"net/url"
	"testing"

	"github.com/fikohc/memelo/webapp/storage"
)

// The migrations run up, down and up again on a database of their own.
func TestMigrations_UpDownUp(t *testing.T) {
	if _, err := testDb.Exec("CREATE DATABASE migtest"); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(testCfg.Postgres.Dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/migtest"
	dsn := u.String()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tables := func() int {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM pg_tables WHERE schemaname = 'public' AND tablename IN ('webapp_job', 'job_object')`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	m, err := storage.NewMigrator(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = m.Close() }()
	if err := m.Up(); err != nil {
		t.Fatalf("up: %v", err)
	}
	if n := tables(); n != 2 {
		t.Fatalf("after up: %d tables, want 2", n)
	}
	var userIdColumn int
	if err := db.QueryRow(`SELECT count(*) FROM information_schema.columns WHERE table_name = 'webapp_job' AND column_name = 'user_id'`).Scan(&userIdColumn); err != nil || userIdColumn != 1 {
		t.Fatalf("after up: webapp_job.user_id columns = %d (%v), want 1", userIdColumn, err)
	}
	if err := m.Down(); err != nil {
		t.Fatalf("down: %v", err)
	}
	if n := tables(); n != 0 {
		t.Fatalf("after down: %d tables, want 0", n)
	}
	if err := m.Up(); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if n := tables(); n != 2 {
		t.Fatalf("after up again: %d tables, want 2", n)
	}
}
