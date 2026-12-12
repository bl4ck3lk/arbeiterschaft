package auth_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/bl4ck3lk/arbeiterschaft/internal/auth"
	"github.com/bl4ck3lk/arbeiterschaft/internal/server"
	"github.com/bl4ck3lk/arbeiterschaft/internal/testdb"
)

const origin = "http://a.localhost:8080"

type fixture struct {
	t   *testing.T
	svc *auth.Service
	h   http.Handler
}

func setup(t *testing.T, secure bool) *fixture {
	pool := testdb.Pool(t)
	svc := &auth.Service{DB: pool, CookieName: "arb_a_session", Secure: secure}
	ui := fstest.MapFS{"index.html": {Data: []byte("PRIVATE")}, "tasks/index.html": {Data: []byte("PRIVATE")},
		"login/index.html": {Data: []byte("LOGIN")}, "_next/x.js": {Data: []byte("JS")}}
	h := server.New(server.Config{UI: ui, DB: pool, Auth: svc, Origin: origin})
	return &fixture{t, svc, h}
}

func (f *fixture) do(method, path, body string, hdr map[string]string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if method == "POST" {
		r.Header.Set("Origin", origin)
	}
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	return w
}

func session(w *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range w.Result().Cookies() {
		if c.Name == "arb_a_session" && c.Value != "" {
			return c
		}
	}
	return nil
}

func (f *fixture) claim(pw string) *http.Cookie {
	tok, err := f.svc.IssueToken(context.Background(), "claim")
	if err != nil {
		f.t.Fatal(err)
	}
	w := f.do("POST", "/api/claim", `{"token":"`+tok+`","password":"`+pw+`"}`, nil)
	if w.Code != 200 {
		f.t.Fatalf("claim: %d %s", w.Code, w.Body)
	}
	return session(w)
}

func TestAnonymousCannotReadPrivateData(t *testing.T) {
	f := setup(t, false)
	for _, p := range []string{"/", "/tasks/abc"} {
		w := f.do("GET", p, "", nil)
		if w.Code != 303 || w.Header().Get("Location") != "/claim/" || strings.Contains(w.Body.String(), "PRIVATE") {
			t.Errorf("%s: %d %s", p, w.Code, w.Header().Get("Location"))
		}
	}
	if w := f.do("GET", "/api/tasks", "", nil); w.Code != 401 {
		t.Errorf("api: %d", w.Code)
	}
	if w := f.do("GET", "/login/", "", nil); w.Code != 200 {
		t.Errorf("login page: %d", w.Code)
	}
	f.claim("correct horse battery")
	if w := f.do("GET", "/", "", nil); w.Code != 303 || w.Header().Get("Location") != "/login/" {
		t.Errorf("after claim: %d %s", w.Code, w.Header().Get("Location"))
	}
}

func TestClaimTokenWorksOnceAndCookieFlags(t *testing.T) {
	f := setup(t, true)
	tok, _ := f.svc.IssueToken(context.Background(), "claim")
	body := `{"token":"` + tok + `","password":"correct horse battery"}`
	w := f.do("POST", "/api/claim", body, nil)
	c := session(w)
	if w.Code != 200 || c == nil {
		t.Fatalf("claim: %d", w.Code)
	}
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode || c.Domain != "" {
		t.Errorf("cookie flags: %+v", c)
	}
	if w := f.do("POST", "/api/claim", body, nil); w.Code != 400 {
		t.Errorf("second claim: %d", w.Code)
	}
	if w := f.do("GET", "/", "", nil, c); w.Code != 200 || w.Body.String() != "PRIVATE" {
		t.Errorf("signed in: %d", w.Code)
	}
	if _, err := f.svc.IssueToken(context.Background(), "claim"); !errors.Is(err, auth.ErrAlreadyOwned) {
		t.Errorf("claim token after claim: %v", err)
	}
}

func TestLoginIssuesNewSessionAndLogoutRevokes(t *testing.T) {
	f := setup(t, false)
	c1 := f.claim("correct horse battery")
	w := f.do("POST", "/api/login", `{"password":"correct horse battery"}`, nil)
	c2 := session(w)
	if w.Code != 200 || c2 == nil || c2.Value == c1.Value {
		t.Fatal("login must issue a fresh session ID")
	}
	f.do("POST", "/api/logout", "{}", nil, c2)
	if w := f.do("GET", "/", "", nil, c2); w.Code != 303 {
		t.Errorf("revoked session: %d", w.Code)
	}
	if w := f.do("GET", "/", "", nil, c1); w.Code != 200 {
		t.Errorf("other session must survive: %d", w.Code)
	}
}

func TestThrottle(t *testing.T) {
	f := setup(t, false)
	f.claim("correct horse battery")
	var last int
	for i := 0; i < 6; i++ {
		last = f.do("POST", "/api/login", `{"password":"wrong wrong wrong"}`, nil).Code
	}
	if last != 429 {
		t.Fatalf("6th failure: %d", last)
	}
	// The right password is also refused while throttled.
	if w := f.do("POST", "/api/login", `{"password":"correct horse battery"}`, nil); w.Code != 429 {
		t.Errorf("throttled good login: %d", w.Code)
	}
}

func TestResetTokenOnceAndRevokesSessions(t *testing.T) {
	f := setup(t, false)
	old := f.claim("correct horse battery")
	tok, err := f.svc.IssueToken(context.Background(), "reset")
	if err != nil {
		t.Fatal(err)
	}
	body := `{"token":"` + tok + `","password":"a brand new password"}`
	w := f.do("POST", "/api/reset", body, nil)
	nu := session(w)
	if w.Code != 200 || nu == nil || nu.Value == old.Value {
		t.Fatalf("reset: %d", w.Code)
	}
	if w := f.do("GET", "/", "", nil, old); w.Code != 303 {
		t.Errorf("old session must be revoked: %d", w.Code)
	}
	if w := f.do("POST", "/api/reset", body, nil); w.Code != 400 {
		t.Errorf("second reset: %d", w.Code)
	}
	if w := f.do("POST", "/api/login", `{"password":"a brand new password"}`, nil); w.Code != 200 {
		t.Errorf("new password: %d", w.Code)
	}
}

func TestOriginGuardAndForgedHeaders(t *testing.T) {
	f := setup(t, false)
	c := f.claim("correct horse battery")
	for name, hdr := range map[string]map[string]string{
		"other app origin": {"Origin": "http://b.localhost:8081"},
		"null origin":      {"Origin": "null"},
		"forged host":      {"Origin": "http://evil.example", "Host": origin[7:], "X-Forwarded-Host": "a.localhost:8080", "X-Forwarded-Proto": "http"},
	} {
		if w := f.do("POST", "/api/logout", "{}", hdr, c); w.Code != 403 {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	r := httptest.NewRequest("POST", "/api/logout", strings.NewReader("{}")) // no Origin header
	r.AddCookie(c)
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Errorf("missing origin: %d", w.Code)
	}
	if w := f.do("GET", "/api/state", "", map[string]string{"Sec-Fetch-Site": "same-site"}, c); w.Code != 403 {
		t.Errorf("cross-site GET: %d", w.Code)
	}
	if v := f.do("GET", "/api/state", "", nil, c).Header().Get("Access-Control-Allow-Origin"); v != "" {
		t.Errorf("CORS header present: %q", v)
	}
	var st map[string]bool
	json.Unmarshal(f.do("GET", "/api/state", "", nil, c).Body.Bytes(), &st)
	if !st["signedIn"] {
		t.Error("session lost after rejected requests")
	}
}

func TestSessionIdleAndAbsoluteExpiry(t *testing.T) {
	f := setup(t, false)
	c := f.claim("correct horse battery")
	ctx := context.Background()
	f.svc.DB.Exec(ctx, `UPDATE sessions SET last_seen_at = now() - interval '9 hours'`)
	if w := f.do("GET", "/", "", nil, c); w.Code != 303 {
		t.Errorf("idle expiry: %d", w.Code)
	}
	c = f.claim2("correct horse battery")
	f.svc.DB.Exec(ctx, `UPDATE sessions SET expires_at = now() - interval '1 second'`)
	if w := f.do("GET", "/", "", nil, c); w.Code != 303 {
		t.Errorf("absolute expiry: %d", w.Code)
	}
}

func (f *fixture) claim2(pw string) *http.Cookie {
	w := f.do("POST", "/api/login", `{"password":"`+pw+`"}`, nil)
	return session(w)
}

func TestParallelFailuresStayWithinLimit(t *testing.T) {
	f := setup(t, false)
	f.claim("correct horse battery")
	done := make(chan int, 20)
	for i := 0; i < 20; i++ {
		go func() { done <- f.do("POST", "/api/login", `{"password":"wrong wrong wrong"}`, nil).Code }()
	}
	bad := 0
	for i := 0; i < 20; i++ {
		if <-done == 401 {
			bad++
		}
	}
	if bad != 5 {
		t.Fatalf("%d attempts reached the password check; limit is 5", bad)
	}
	// A host reset lifts the lockout.
	tok, _ := f.svc.IssueToken(context.Background(), "reset")
	f.do("POST", "/api/reset", `{"token":"`+tok+`","password":"a brand new password"}`, nil)
	if w := f.do("POST", "/api/login", `{"password":"a brand new password"}`, nil); w.Code != 200 {
		t.Errorf("after reset: %d", w.Code)
	}
}

func TestBadTokenSkipsPasswordHash(t *testing.T) {
	f := setup(t, false)
	if w := f.do("POST", "/api/claim", `{"token":"nope","password":"correct horse battery"}`, nil); w.Code != 400 {
		t.Errorf("bad claim token: %d", w.Code)
	}
}

// Live checks a session without renewing it, so a stream cannot keep an idle session alive.
func TestLiveDoesNotRenewTheIdleTimer(t *testing.T) {
	f := setup(t, false)
	c := f.claim("correct horse battery")
	ctx := context.Background()
	f.svc.DB.Exec(ctx, `UPDATE sessions SET last_seen_at = now() - interval '1 hour'`)
	var before, after time.Time
	f.svc.DB.QueryRow(ctx, `SELECT last_seen_at FROM sessions`).Scan(&before)
	if !f.svc.Live(ctx, c.Value) {
		t.Fatal("a recent session must be live")
	}
	f.svc.DB.QueryRow(ctx, `SELECT last_seen_at FROM sessions`).Scan(&after)
	if !after.Equal(before) {
		t.Fatal("Live renewed the idle timer")
	}
	f.svc.DB.Exec(ctx, `UPDATE sessions SET last_seen_at = now() - interval '9 hours'`)
	if f.svc.Live(ctx, c.Value) {
		t.Fatal("an idle session must not be live")
	}
}
