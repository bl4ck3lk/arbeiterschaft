package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

type pinger struct{ err error }

func (p pinger) Ping(context.Context) error { return p.err }

var ui = fstest.MapFS{
	"index.html":          {Data: []byte("HOME")},
	"tasks/index.html":    {Data: []byte("TASK")},
	"_next/a.js":          {Data: []byte("JS")},
	"settings/index.html": {Data: []byte("SET")},
}

func get(h http.Handler, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	return w
}

func TestRoutes(t *testing.T) {
	h := New(Config{UI: ui, DB: pinger{}, Origin: "http://a.localhost:8080"})
	cases := map[string]struct {
		code int
		body string
	}{
		"/":               {200, "HOME"},
		"/tasks/new-id1":  {200, "TASK"}, // ID unknown at build time
		"/tasks/new-id1/": {200, "TASK"}, // canonical form under trailingSlash
		"/_next/a.js":     {200, "JS"},
		"/missing":        {404, ""},
		"/settings/":      {200, "SET"},
		"/nothing/":       {404, ""},
		"/healthz":        {200, "ok"},
	}
	for path, want := range cases {
		w := get(h, path)
		if w.Code != want.code || !strings.Contains(w.Body.String(), want.body) {
			t.Errorf("%s: got %d %q", path, w.Code, w.Body.String())
		}
	}
	if w := get(h, "/"); w.Header().Get("X-Frame-Options") != "DENY" {
		t.Error("missing security header")
	}
}

func TestHealthFailsWithoutDB(t *testing.T) {
	if w := get(New(Config{UI: ui, DB: pinger{errors.New("down")}, Origin: "http://a.localhost:8080"}), "/healthz"); w.Code != 503 {
		t.Fatalf("got %d", w.Code)
	}
}

func TestAPIMountedAlongsideUI(t *testing.T) {
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("API " + r.Method)) })
	h := New(Config{UI: ui, DB: pinger{}, Origin: "http://a.localhost:8080", API: api})
	if w := get(h, "/api/anything"); w.Body.String() != "API GET" {
		t.Fatalf("%q", w.Body)
	}
	r := httptest.NewRequest("POST", "/api/x", nil)
	r.Header.Set("Origin", "http://a.localhost:8080")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Body.String() != "API POST" {
		t.Fatalf("%q", w.Body)
	}
}

// A path that climbs out of a public prefix must not count as public.
func TestDotSegmentsAreNotPublic(t *testing.T) {
	for p, want := range map[string]bool{
		"/login/": true, "/login": true, "/_next/a.js": true, "/api/login": true,
		"/login/../tasks/": false, "/login/..": false, "/_next/../api/tasks": false,
		"/login//x": false, "/claim/./x": false,
	} {
		if got := isPublic(p); got != want {
			t.Errorf("isPublic(%q) = %v, want %v", p, got, want)
		}
	}
}
