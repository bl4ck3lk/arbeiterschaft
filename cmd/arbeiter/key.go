package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/bl4ck3lk/arbeiterschaft/internal/crypto"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

const keyCheckAAD = "installation.key_check"

// openKeyring loads the installation key and proves it matches the data.
// Encrypted data without a matching key stops startup with restore guidance.
func openKeyring(ctx context.Context, pool *pgxpool.Pool, dir string) (*crypto.Keyring, error) {
	var check []byte
	if err := pool.QueryRow(ctx, `SELECT key_check FROM installation`).Scan(&check); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	keys, err := crypto.Load(dir)
	switch {
	case errors.Is(err, crypto.ErrKeyMissing) && check != nil:
		return nil, fmt.Errorf(`the installation key is missing from %s, but this database has encrypted data.
Restore the key backup that matches the database dump (scripts/restore.sh does this).
Without a key backup, run "docker compose run --rm app credential-reset":
it creates a new key and deletes every stored provider key. Other data stays.
A password reset cannot recover the key`, dir)
	case errors.Is(err, crypto.ErrKeyMissing):
		if keys, err = crypto.Generate(dir); err != nil {
			return nil, err
		}
	case err != nil:
		return nil, err
	}
	if check != nil {
		if _, err := keys.Open(check, keyCheckAAD); err != nil {
			return nil, errors.New("the installation key in " + dir + " does not match this database. Restore the key backup that belongs to this data, or run credential-reset")
		}
		return keys, nil
	}
	sealed, err := keys.Seal([]byte("arbeiter"), keyCheckAAD)
	if err != nil {
		return nil, err
	}
	_, err = pool.Exec(ctx, `UPDATE installation SET key_check=$1`, sealed)
	return keys, err
}

// credentialReset creates a new key, deletes every provider key and keeps all
// other data. Run it with the app service stopped.
func credentialReset() error {
	u, err := dbURL()
	if err != nil {
		return err
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, u)
	if err != nil {
		return err
	}
	defer pool.Close()
	keys, err := crypto.Generate(envOr("KEY_DIR", "/key"))
	if err != nil {
		return err
	}
	sealed, err := keys.Seal([]byte("arbeiter"), keyCheckAAD)
	if err != nil {
		return err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `UPDATE connections SET key_ciphertext=NULL`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE installation SET key_check=$1`, sealed); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	fmt.Println("New installation key written. All stored provider keys were deleted. Re-enter them in Settings.")
	fmt.Println("Back up the new key: scripts/backup.sh")
	return nil
}
