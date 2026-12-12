package auth_test

import (
	"context"
	"testing"
	"time"
)

func TestLoginPurgesOldRowsAndJSONIsNotCached(t *testing.T) {
	f := setup(t, false)
	f.claim("correct horse battery")
	ctx := context.Background()
	f.svc.DB.Exec(ctx, `INSERT INTO sessions (id_hash, expires_at) VALUES ('\x01', now() - interval '1 hour')`)
	f.svc.DB.Exec(ctx, `INSERT INTO login_failures (key, at) VALUES ('addr:old', now() - interval '3 days')`)
	f.svc.DB.Exec(ctx, `INSERT INTO auth_tokens (kind, token_hash, expires_at) VALUES ('claim', '\x02', now() - interval '3 days')`)

	w := f.do("POST", "/api/login", `{"password":"correct horse battery"}`, nil)
	if w.Code != 200 {
		t.Fatalf("login: %d", w.Code)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q", w.Header().Get("Cache-Control"))
	}
	for table, where := range map[string]string{
		"sessions":       "expires_at < now()",
		"login_failures": "at < now() - interval '1 day'",
		"auth_tokens":    "expires_at < now() - interval '1 day'",
	} {
		var n int
		f.svc.DB.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE `+where).Scan(&n)
		if n != 0 {
			t.Errorf("%s still holds %d stale rows", table, n)
		}
	}
}

// A reset waits for a sign-in that is in progress, so the sign-in cannot create a session
// from the old password after the reset has revoked all sessions.
func TestResetWaitsForTheLoginLock(t *testing.T) {
	f := setup(t, false)
	f.claim("correct horse battery")
	ctx := context.Background()
	tok, err := f.svc.IssueToken(ctx, "reset")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := f.svc.DB.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(7263515)`); err != nil { // what a sign-in holds
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := f.svc.Reset(ctx, tok, "a brand new password"); done <- err }()
	select {
	case err := <-done:
		t.Fatalf("reset finished while a sign-in held the lock: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	tx.Rollback(ctx)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestLogoutReportsAFailedSessionDelete(t *testing.T) {
	f := setup(t, false)
	c := f.claim("correct horse battery")
	if _, err := f.svc.DB.Exec(context.Background(), `CREATE FUNCTION refuse() RETURNS trigger AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$ LANGUAGE plpgsql;
		CREATE TRIGGER refuse BEFORE DELETE ON sessions FOR EACH ROW EXECUTE FUNCTION refuse()`); err != nil {
		t.Fatal(err)
	}
	w := f.do("POST", "/api/logout", `{}`, nil, c)
	if w.Code != 500 {
		t.Fatalf("logout answered %d when the delete failed", w.Code)
	}
	for _, sc := range w.Result().Cookies() {
		if sc.MaxAge < 0 {
			t.Fatal("the cookie must stay when the session was not deleted")
		}
	}
}
