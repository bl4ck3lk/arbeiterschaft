// Package migrate applies numbered, forward-only SQL migrations.
package migrate

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

//go:embed sql/*.sql
var embedded embed.FS

// Embedded returns the migrations compiled into the binary.
func Embedded() fs.FS {
	sub, _ := fs.Sub(embedded, "sql")
	return sub
}

const lockID = 7263514 // advisory lock so concurrent starts do not race

type migration struct {
	version  int
	name     string
	checksum string
	sql      string
}

func load(fsys fs.FS) ([]migration, error) {
	files, err := fs.Glob(fsys, "*.sql")
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	var ms []migration
	for i, f := range files {
		num, _, ok := strings.Cut(f, "_")
		v, err := strconv.Atoi(num)
		if !ok || err != nil || v != i+1 {
			return nil, fmt.Errorf("migration %q: files must be numbered 0001_, 0002_ ... without gaps", f)
		}
		b, err := fs.ReadFile(fsys, f)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(b)
		ms = append(ms, migration{v, f, hex.EncodeToString(sum[:]), string(b)})
	}
	return ms, nil
}

// Run applies pending migrations. It fails if an applied migration's
// checksum differs from its file, because published migrations are immutable.
func Run(ctx context.Context, conn *pgx.Conn, fsys fs.FS) error {
	ms, err := load(fsys)
	if err != nil {
		return err
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, lockID); err != nil {
		return err
	}
	defer conn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, lockID)

	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version int PRIMARY KEY, name text NOT NULL, checksum text NOT NULL,
		applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		return err
	}
	rows, err := conn.Query(ctx, `SELECT version, checksum FROM schema_migrations`)
	if err != nil {
		return err
	}
	applied := map[int]string{}
	for rows.Next() {
		var v int
		var c string
		if err := rows.Scan(&v, &c); err != nil {
			return err
		}
		applied[v] = c
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	// Check the whole history before the first change, so an incompatible database is never modified.
	known := map[int]bool{}
	for _, m := range ms {
		known[m.version] = true
		if c, ok := applied[m.version]; ok && c != m.checksum {
			return fmt.Errorf("migration %s was changed after it was applied; add a new migration instead", m.name)
		}
	}
	for v := range applied {
		if !known[v] {
			return fmt.Errorf("database has migration %d that this binary does not know; run a newer binary", v)
		}
	}
	for _, m := range ms {
		if _, ok := applied[m.version]; ok {
			continue
		}
		tx, err := conn.Begin(ctx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, m.sql); err != nil {
			tx.Rollback(ctx)
			return fmt.Errorf("migration %s: %w", m.name, err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO schema_migrations (version, name, checksum) VALUES ($1,$2,$3)`,
			m.version, m.name, m.checksum); err != nil {
			tx.Rollback(ctx)
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
	}
	return nil
}
