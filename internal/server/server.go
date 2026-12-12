// Package server serves the embedded UI, the API and the health endpoint.
package server

import (
	"context"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/bl4ck3lk/arbeiterschaft/internal/auth"
)

// Pinger reports whether the database is reachable.
type Pinger interface {
	Ping(ctx context.Context) error
}

// Config wires the server.
type Config struct {
	UI     fs.FS
	DB     Pinger
	Auth   *auth.Service
	Origin string       // the public origin from setup; never derived from request headers
	API    http.Handler // private API routes; may be nil
}

// Paths that need no session. Everything else is private.
var publicPrefixes = []string{"/login/", "/claim/", "/recover/", "/_next/"}
var publicExact = map[string]bool{
	"/healthz": true, "/favicon.ico": true,
	"/api/state": true, "/api/claim": true, "/api/login": true, "/api/reset": true,
}

func isPublic(p string) bool {
	// A path with dot segments or doubled slashes is never public. Without this,
	// "/login/../x" (sent as /login/%2e%2e/x) would match the "/login/" prefix.
	if c := path.Clean(p); c != p && c+"/" != p {
		return false
	}
	if publicExact[p] {
		return true
	}
	for _, pre := range publicPrefixes {
		if strings.HasPrefix(p, pre) || p == strings.TrimSuffix(pre, "/") {
			return true
		}
	}
	return false
}

// New returns the HTTP handler for the app.
func New(c Config) http.Handler {
	mux := http.NewServeMux()
	files := http.FileServerFS(c.UI)

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := c.DB.Ping(ctx); err != nil {
			http.Error(w, "database unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"ok"}`))
	})
	if c.Auth != nil {
		c.Auth.Routes(mux)
	}
	if c.API != nil {
		for _, m := range []string{"GET", "POST", "PUT", "DELETE"} {
			mux.Handle(m+" /api/", c.API) // per method: a bare "/api/" conflicts with "GET /"
		}
	}

	// Task pages share one static shell. The page reads the task ID from the
	// URL, so a direct visit works for IDs created after the build.
	mux.HandleFunc("GET /tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		serveFile(w, r, c.UI, "tasks/index.html")
	})

	mux.HandleFunc("GET /tasks/{id}/{$}", func(w http.ResponseWriter, r *http.Request) {
		serveFile(w, r, c.UI, "tasks/index.html")
	})

	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			serveFile(w, r, c.UI, "index.html")
			return
		}
		if strings.HasSuffix(r.URL.Path, "/") {
			// Directory pages such as /settings/ and /login/ (the session check ran already).
			if _, err := fs.Stat(c.UI, strings.Trim(r.URL.Path, "/")+"/index.html"); err != nil {
				http.NotFound(w, r)
				return
			}
			serveFile(w, r, c.UI, strings.Trim(r.URL.Path, "/")+"/index.html")
			return
		}
		files.ServeHTTP(w, r)
	})

	var h http.Handler = mux
	if c.Auth != nil {
		h = requireSession(c.Auth, h)
	}
	return securityHeaders(originGuard(c.Origin, h))
}

func serveFile(w http.ResponseWriter, r *http.Request, ui fs.FS, name string) {
	b, err := fs.ReadFile(ui, name)
	if err != nil {
		http.Error(w, "UI not built", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b)
}

// requireSession blocks every non-public path before any handler runs.
func requireSession(a *auth.Service, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isPublic(r.URL.Path) || a.SignedIn(r) {
			next.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error":"sign in required"}`))
			return
		}
		to := "/login/"
		if ok, err := a.Claimed(r.Context()); err == nil && !ok {
			to = "/claim/"
		}
		http.Redirect(w, r, to, http.StatusSeeOther)
	})
}

// originGuard rejects every state-changing request whose Origin header is
// missing or differs from the configured public origin, and API requests that
// the browser marks as cross-site. It never reads Host or X-Forwarded-*.
func originGuard(origin string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			if strings.HasPrefix(r.URL.Path, "/api/") {
				if s := r.Header.Get("Sec-Fetch-Site"); s != "" && s != "same-origin" && s != "none" {
					http.Error(w, "cross-origin request refused", http.StatusForbidden)
					return
				}
			}
		default:
			if r.Header.Get("Origin") != origin {
				http.Error(w, "origin not allowed", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}
