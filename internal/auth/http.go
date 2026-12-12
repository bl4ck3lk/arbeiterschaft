package auth

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"
)

// Cookie reads the session ID from the request.
func (s *Service) cookie(r *http.Request) string {
	c, err := r.Cookie(s.CookieName)
	if err != nil {
		return ""
	}
	return c.Value
}

func (s *Service) setCookie(w http.ResponseWriter, sid string, clear bool) {
	c := &http.Cookie{
		Name: s.CookieName, Value: sid, Path: "/", // no Domain: host-only
		HttpOnly: true, Secure: s.Secure, SameSite: http.SameSiteStrictMode,
	}
	if clear {
		c.Value, c.MaxAge = "", -1
	}
	http.SetCookie(w, c)
}

// SignedIn reports whether the request carries a live session.
func (s *Service) SignedIn(r *http.Request) bool { return s.Valid(r.Context(), s.cookie(r)) }

// SessionLive is SignedIn without renewing the idle timer. Long-lived streams use it.
func (s *Service) SessionLive(r *http.Request) bool { return s.Live(r.Context(), s.cookie(r)) }

// ClientAddr is the TCP peer address. Forwarded headers are never trusted.
func ClientAddr(r *http.Request) string {
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return h
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	msg := "internal error"
	switch {
	case errors.Is(err, ErrInvalidToken):
		code, msg = http.StatusBadRequest, err.Error()
	case errors.Is(err, ErrWeakPassword):
		code, msg = http.StatusBadRequest, err.Error()
	case errors.Is(err, ErrAlreadyOwned):
		code, msg = http.StatusConflict, err.Error()
	case errors.Is(err, ErrNotClaimed):
		code, msg = http.StatusConflict, err.Error()
	case errors.Is(err, ErrBadLogin):
		code, msg = http.StatusUnauthorized, err.Error()
	case errors.Is(err, ErrThrottled):
		code, msg = http.StatusTooManyRequests, err.Error()
	}
	writeJSON(w, code, map[string]string{"error": msg})
}

type creds struct {
	Token    string `json:"token"`
	Password string `json:"password"`
}

func readCreds(w http.ResponseWriter, r *http.Request) (creds, bool) {
	var c creds
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return c, false
	}
	return c, true
}

// Routes registers the public auth endpoints on mux.
func (s *Service) Routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) {
		claimed, err := s.Claimed(r.Context())
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, 200, map[string]bool{"claimed": claimed, "signedIn": s.SignedIn(r)})
	})
	mux.HandleFunc("POST /api/claim", func(w http.ResponseWriter, r *http.Request) {
		c, ok := readCreds(w, r)
		if !ok {
			return
		}
		sid, err := s.Claim(r.Context(), strings.TrimSpace(c.Token), c.Password)
		if err != nil {
			fail(w, err)
			return
		}
		s.setCookie(w, sid, false)
		writeJSON(w, 200, map[string]bool{"ok": true})
	})
	mux.HandleFunc("POST /api/login", func(w http.ResponseWriter, r *http.Request) {
		c, ok := readCreds(w, r)
		if !ok {
			return
		}
		sid, err := s.Login(r.Context(), c.Password, ClientAddr(r))
		if err != nil {
			fail(w, err)
			return
		}
		s.setCookie(w, sid, false)
		writeJSON(w, 200, map[string]bool{"ok": true})
	})
	mux.HandleFunc("POST /api/reset", func(w http.ResponseWriter, r *http.Request) {
		c, ok := readCreds(w, r)
		if !ok {
			return
		}
		sid, err := s.Reset(r.Context(), strings.TrimSpace(c.Token), c.Password)
		if err != nil {
			fail(w, err)
			return
		}
		s.setCookie(w, sid, false)
		writeJSON(w, 200, map[string]bool{"ok": true})
	})
	mux.HandleFunc("POST /api/logout", func(w http.ResponseWriter, r *http.Request) {
		if err := s.Logout(r.Context(), s.cookie(r)); err != nil {
			// The session still exists. Keep the cookie so the owner can try again.
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not sign out; try again"})
			return
		}
		s.setCookie(w, "", true)
		writeJSON(w, 200, map[string]bool{"ok": true})
	})
}
