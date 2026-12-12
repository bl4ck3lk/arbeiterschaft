package migrate

import (
	"context"
	"os"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
)

func conn(t *testing.T) *pgx.Conn {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	c, err := pgx.Connect(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close(context.Background()) }) // closing the session releases the lock
	// Packages run in parallel and share one database. Same lock as internal/testdb.
	if _, err := c.Exec(context.Background(), `SELECT pg_advisory_lock(7263516)`); err != nil {
		t.Fatal(err)
	}
	c.Exec(context.Background(), `DROP SCHEMA public CASCADE; CREATE SCHEMA public`)
	return c
}

func TestRunAppliesOnceAndDetectsChange(t *testing.T) {
	c := conn(t)
	ctx := context.Background()
	fsys := fstest.MapFS{"0001_a.sql": {Data: []byte("CREATE TABLE a (id int)")}}
	for i := 0; i < 2; i++ { // second run is a no-op
		if err := Run(ctx, c, fsys); err != nil {
			t.Fatal(err)
		}
	}
	fsys["0001_a.sql"] = &fstest.MapFile{Data: []byte("CREATE TABLE a (id bigint)")}
	if err := Run(ctx, c, fsys); err == nil {
		t.Fatal("expected checksum error")
	}
}

func TestRunRejectsGapAndUnknownApplied(t *testing.T) {
	c := conn(t)
	ctx := context.Background()
	if err := Run(ctx, c, fstest.MapFS{"0002_a.sql": {Data: []byte("SELECT 1")}}); err == nil {
		t.Fatal("expected numbering error")
	}
	two := fstest.MapFS{"0001_a.sql": {Data: []byte("SELECT 1")}, "0002_b.sql": {Data: []byte("SELECT 2")}}
	if err := Run(ctx, c, two); err != nil {
		t.Fatal(err)
	}
	if err := Run(ctx, c, fstest.MapFS{"0001_a.sql": {Data: []byte("SELECT 1")}}); err == nil {
		t.Fatal("expected unknown-migration error")
	}
}

func TestEmbeddedLoads(t *testing.T) {
	if _, err := load(Embedded()); err != nil {
		t.Fatal(err)
	}
}
