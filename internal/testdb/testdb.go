// Package testdb gives tests a freshly migrated PostgreSQL database.
package testdb

import (
	"context"
	"os"
	"testing"

	"github.com/bl4ck3lk/arbeiterschaft/internal/migrate"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Pool resets the public schema, applies all migrations and returns a pool.
// It skips the test when TEST_DATABASE_URL is not set.
func Pool(t testing.TB) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	// Packages run in parallel and share one database. Hold a lock until the test ends.
	lock, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lock.Close(context.Background()) }) // closing the session releases the lock
	if _, err := lock.Exec(ctx, `SELECT pg_advisory_lock(7263516)`); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public`); err != nil {
		t.Fatal(err)
	}
	c, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	if err := migrate.Run(ctx, c.Conn(), migrate.Embedded()); err != nil {
		t.Fatal(err)
	}
	return pool
}
