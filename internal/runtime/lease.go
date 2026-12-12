package runtime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"

	"github.com/jackc/pgx/v5"
)

// Every claim of a run carries its own token (the worker ID, a slash, and random bytes). A run
// reclaimed after a stall gets a new token, so the first execution can see that it lost the run
// and writes that it still tries to make are refused.
type ownerKey struct{}

func newOwner(workerID string) string {
	b := make([]byte, 8)
	rand.Read(b)
	return workerID + "/" + hex.EncodeToString(b)
}

func withOwner(ctx context.Context, owner string) context.Context {
	return context.WithValue(ctx, ownerKey{}, owner)
}

func ownerOf(ctx context.Context) string {
	s, _ := ctx.Value(ownerKey{}).(string)
	return s
}

// errLostClaim means another worker holds the run now.
var errLostClaim = errors.New("this run was claimed by another worker")

// holdClaim checks that the run is still claimed by this execution, and keeps it so until tx ends:
// a shared row lock makes a concurrent claim skip the run. Callers lock the task row first, so the
// lock order is the same as in Cancel. Without an owner in ctx (tests that call the
// loop pieces directly) it allows the write.
func holdClaim(ctx context.Context, tx pgx.Tx, runID int64) (bool, error) {
	owner := ownerOf(ctx)
	if owner == "" {
		return true, nil
	}
	var one int
	err := tx.QueryRow(ctx, `SELECT 1 FROM runs WHERE id=$1 AND claimed_by=$2 AND status='running' FOR SHARE`, runID, owner).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// ownerOr returns the claim token in ctx, or def when there is none.
func ownerOr(ctx context.Context, def string) string {
	if o := ownerOf(ctx); o != "" {
		return o
	}
	return def
}
