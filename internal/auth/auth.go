// Package auth implements owner claim, sign-in, sessions and password reset.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/argon2"
)

var (
	ErrInvalidToken = errors.New("token is invalid, expired or already used")
	ErrAlreadyOwned = errors.New("this app is already claimed")
	ErrNotClaimed   = errors.New("this app is not claimed yet")
	ErrBadLogin     = errors.New("wrong password")
	ErrThrottled    = errors.New("too many failed attempts; try again later")
	ErrWeakPassword = errors.New("password must be at least 12 characters")
)

const (
	ClaimTTL     = time.Hour
	ResetTTL     = 15 * time.Minute
	IdleTimeout  = 8 * time.Hour
	AbsoluteLife = 7 * 24 * time.Hour
	failWindow   = 15 * time.Minute
	maxFailures  = 5
)

// Service holds the auth state for one installation.
type Service struct {
	DB         *pgxpool.Pool
	CookieName string
	Secure     bool // set the Secure cookie flag (HTTPS origin)
}

// loginLock serializes sign-ins and password resets.
const loginLock int64 = 7263515

func random128() (string, error) {
	b := make([]byte, 32) // 256 bits
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func hash(s string) []byte { h := sha256.Sum256([]byte(s)); return h[:] }

// Argon2id parameters; the encoded form carries them so they can change later.
const (
	argonTime, argonMem, argonThreads, argonKey = 2, 64 * 1024, 2, 32
)

// hashSlots bounds concurrent Argon2 work, which uses 64 MiB each.
var hashSlots = make(chan struct{}, 2)

func hashPassword(pw string) (string, error) {
	hashSlots <- struct{}{}
	defer func() { <-hashSlots }()
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	k := argon2.IDKey([]byte(pw), salt, argonTime, argonMem, argonThreads, argonKey)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, argonMem, argonTime, argonThreads,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(k)), nil
}

func checkPassword(encoded, pw string) bool {
	parts := strings.Split(encoded, "$") // "", argon2id, v=, m=,t=,p=, salt, key
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false
	}
	var m, t, p int
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &m, &t, &p); err != nil {
		return false
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(parts[4])
	want, err2 := base64.RawStdEncoding.DecodeString(parts[5])
	if err1 != nil || err2 != nil || len(want) == 0 {
		return false
	}
	hashSlots <- struct{}{}
	defer func() { <-hashSlots }()
	got := argon2.IDKey([]byte(pw), salt, uint32(t), uint32(m), uint8(p), uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

// Claimed reports whether an owner exists.
func (s *Service) Claimed(ctx context.Context) (bool, error) {
	var n int
	err := s.DB.QueryRow(ctx, `SELECT count(*) FROM owner`).Scan(&n)
	return n > 0, err
}

// IssueToken creates a host-issued token. The plaintext is returned once.
func (s *Service) IssueToken(ctx context.Context, kind string) (string, error) {
	claimed, err := s.Claimed(ctx)
	if err != nil {
		return "", err
	}
	ttl := ClaimTTL
	switch {
	case kind == "claim" && claimed:
		return "", ErrAlreadyOwned
	case kind == "reset" && !claimed:
		return "", ErrNotClaimed
	case kind == "reset":
		ttl = ResetTTL
	case kind != "claim":
		return "", fmt.Errorf("unknown token kind %q", kind)
	}
	tok, err := random128()
	if err != nil {
		return "", err
	}
	_, err = s.DB.Exec(ctx, `INSERT INTO auth_tokens (kind, token_hash, expires_at) VALUES ($1,$2,now()+$3::interval)`,
		kind, hash(tok), fmt.Sprintf("%d seconds", int(ttl.Seconds())))
	return tok, err
}

// tokenLive checks a token without using it, so the expensive password hash
// runs only for a token that can succeed.
func (s *Service) tokenLive(ctx context.Context, kind, tok string) error {
	var ok bool
	err := s.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM auth_tokens
		WHERE kind=$1 AND token_hash=$2 AND used_at IS NULL AND expires_at > now())`, kind, hash(tok)).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return ErrInvalidToken
	}
	return nil
}

func consume(ctx context.Context, tx pgx.Tx, kind, tok string) error {
	tag, err := tx.Exec(ctx, `UPDATE auth_tokens SET used_at = now()
		WHERE kind=$1 AND token_hash=$2 AND used_at IS NULL AND expires_at > now()`, kind, hash(tok))
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrInvalidToken
	}
	return nil
}

func (s *Service) createSession(ctx context.Context, tx pgx.Tx) (string, error) {
	id, err := random128()
	if err != nil {
		return "", err
	}
	_, err = tx.Exec(ctx, `INSERT INTO sessions (id_hash, expires_at) VALUES ($1, now()+$2::interval)`,
		hash(id), fmt.Sprintf("%d seconds", int(AbsoluteLife.Seconds())))
	return id, err
}

func checkNew(pw string) error {
	if len(pw) < 12 {
		return ErrWeakPassword
	}
	return nil
}

// Claim consumes a claim token, sets the owner password and signs in.
func (s *Service) Claim(ctx context.Context, token, password string) (string, error) {
	if err := checkNew(password); err != nil {
		return "", err
	}
	if err := s.tokenLive(ctx, "claim", token); err != nil {
		return "", err
	}
	h, err := hashPassword(password)
	if err != nil {
		return "", err
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	if err := consume(ctx, tx, "claim", token); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO owner (password_hash) VALUES ($1)`, h); err != nil {
		var pg *pgconn.PgError
		if errors.As(err, &pg) && pg.Code == "23505" {
			return "", ErrAlreadyOwned // unique singleton
		}
		return "", err // a transient database error is not "already claimed"
	}
	sid, err := s.createSession(ctx, tx)
	if err != nil {
		return "", err
	}
	return sid, tx.Commit(ctx)
}

// Reset consumes a reset token, replaces the password and revokes all sessions.
func (s *Service) Reset(ctx context.Context, token, password string) (string, error) {
	if err := checkNew(password); err != nil {
		return "", err
	}
	if err := s.tokenLive(ctx, "reset", token); err != nil {
		return "", err
	}
	h, err := hashPassword(password)
	if err != nil {
		return "", err
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	// Login holds this lock from reading the hash to creating its session. Taking it here
	// means a login cannot finish with the old password after the reset has revoked sessions.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, loginLock); err != nil {
		return "", err
	}
	if err := consume(ctx, tx, "reset", token); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `UPDATE owner SET password_hash=$1, updated_at=now()`, h); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM sessions`); err != nil {
		return "", err
	}
	// A host-issued reset also lifts a lockout caused by failed sign-ins.
	if _, err := tx.Exec(ctx, `DELETE FROM login_failures`); err != nil {
		return "", err
	}
	sid, err := s.createSession(ctx, tx)
	if err != nil {
		return "", err
	}
	return sid, tx.Commit(ctx)
}

// Login checks the password. addr is the client address from the TCP connection.
// Attempts are serialized with an advisory lock, so parallel requests cannot
// pass the failure check together and exceed the limit.
//
// The per-account limit lets anyone who can reach the app lock the owner out
// for the failure window. The owner can lift it with `token reset` on the host.
func (s *Service) Login(ctx context.Context, password, addr string) (string, error) {
	keys := []string{"addr:" + addr, "account:owner"}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, loginLock); err != nil {
		return "", err
	}
	// Opportunistic cleanup, so old failures, expired sessions and spent tokens do not pile up.
	for _, q := range []string{
		`DELETE FROM login_failures WHERE at < now() - interval '1 day'`,
		`DELETE FROM sessions WHERE expires_at < now()`,
		`DELETE FROM auth_tokens WHERE expires_at < now() - interval '1 day'`,
	} {
		if _, err := tx.Exec(ctx, q); err != nil {
			return "", err
		}
	}
	for _, k := range keys {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM login_failures WHERE key=$1 AND at > now()-$2::interval`,
			k, fmt.Sprintf("%d seconds", int(failWindow.Seconds()))).Scan(&n); err != nil {
			return "", err
		}
		if n >= maxFailures {
			return "", ErrThrottled
		}
	}
	var enc string
	err = tx.QueryRow(ctx, `SELECT password_hash FROM owner`).Scan(&enc)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotClaimed
	}
	if err != nil {
		return "", err
	}
	if !checkPassword(enc, password) {
		for _, k := range keys {
			if _, err := tx.Exec(ctx, `INSERT INTO login_failures (key) VALUES ($1)`, k); err != nil {
				return "", err
			}
		}
		if err := tx.Commit(ctx); err != nil {
			return "", err
		}
		return "", ErrBadLogin
	}
	sid, err := s.createSession(ctx, tx)
	if err != nil {
		return "", err
	}
	return sid, tx.Commit(ctx)
}

// Valid reports whether the session ID is live, and refreshes its idle timer.
func (s *Service) Valid(ctx context.Context, sid string) bool {
	if sid == "" {
		return false
	}
	tag, err := s.DB.Exec(ctx, `UPDATE sessions SET last_seen_at = now()
		WHERE id_hash=$1 AND expires_at > now() AND last_seen_at > now()-$2::interval`,
		hash(sid), fmt.Sprintf("%d seconds", int(IdleTimeout.Seconds())))
	return err == nil && tag.RowsAffected() == 1
}

// Live reports whether a session is still valid without renewing its idle timer. A stream that checks
// it often must not keep an idle session alive.
func (s *Service) Live(ctx context.Context, sid string) bool {
	if sid == "" {
		return false
	}
	var one int
	err := s.DB.QueryRow(ctx, `SELECT 1 FROM sessions WHERE id_hash=$1 AND expires_at > now() AND last_seen_at > now()-$2::interval`,
		hash(sid), fmt.Sprintf("%d seconds", int(IdleTimeout.Seconds()))).Scan(&one)
	return err == nil
}

// Logout deletes one session.
func (s *Service) Logout(ctx context.Context, sid string) error {
	_, err := s.DB.Exec(ctx, `DELETE FROM sessions WHERE id_hash=$1`, hash(sid))
	return err
}
