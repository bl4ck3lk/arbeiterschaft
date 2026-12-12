package tools

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"
)

type invocationCtx struct{}

// WithInvocation attaches the ID of the tool invocation that a call runs for,
// so outbound requests can be logged against it.
func WithInvocation(ctx context.Context, id int64) context.Context {
	return context.WithValue(ctx, invocationCtx{}, id)
}

func invocationID(ctx context.Context) int64 {
	id, _ := ctx.Value(invocationCtx{}).(int64)
	return id
}

// refusedAddr is the error of a connection that the address check refused.
type refusedAddr struct{ msg string }

func (e refusedAddr) Error() string { return e.msg }

// egressLog saves one egress_log row for each request that passes through it.
// A redirect is a new request, so each hop gets its own row. A failure to save
// a row is logged and does not fail the request.
type egressLog struct {
	base http.RoundTripper
	db   *pgxpool.Pool
	tool string
}

// logged returns a copy of hc that records its requests in egress_log.
func (w *WebTools) logged(hc *http.Client, tool string) *http.Client {
	if w.Registry == nil || w.Registry.DB == nil {
		return hc
	}
	c := *hc
	base := c.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	c.Transport = &egressLog{base: base, db: w.Registry.DB, tool: tool}
	return &c
}

func (l *egressLog) RoundTrip(req *http.Request) (*http.Response, error) {
	var mu sync.Mutex
	var addr string
	var gotConn bool
	trace := &httptrace.ClientTrace{
		// ConnectStart also runs for a dial that the address check then refuses.
		ConnectStart: func(_, a string) {
			mu.Lock()
			if !gotConn {
				addr = a
			}
			mu.Unlock()
		},
		GotConn: func(i httptrace.GotConnInfo) {
			if i.Conn == nil || i.Conn.RemoteAddr() == nil {
				return
			}
			mu.Lock()
			addr, gotConn = i.Conn.RemoteAddr().String(), true
			mu.Unlock()
		},
	}
	start := time.Now()
	resp, err := l.base.RoundTrip(req.WithContext(httptrace.WithClientTrace(req.Context(), trace)))
	ms := time.Since(start).Milliseconds()

	outcome, errText := "response", ""
	var status any
	var refused refusedAddr
	switch {
	case err == nil:
		status = resp.StatusCode
	case errors.As(err, &refused):
		outcome, errText = "refused", refused.msg
	default:
		outcome, errText = "failed", err.Error()
	}
	var inv any
	if id := invocationID(req.Context()); id != 0 {
		inv = id
	}
	mu.Lock()
	a := addr
	mu.Unlock()

	ctx, cancel := context.WithTimeout(context.WithoutCancel(req.Context()), 5*time.Second)
	defer cancel()
	if _, dbErr := l.db.Exec(ctx, `WITH expired AS (DELETE FROM egress_log WHERE created_at < now() - interval '30 days')
		INSERT INTO egress_log (invocation_id, task_id, tool, method, url, host, address, outcome, status, error, duration_ms)
		VALUES ($1, (SELECT task_id FROM tool_invocations WHERE id=$1), $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		inv, l.tool, req.Method, cleanPGText(req.URL.String(), 0), strings.ToLower(req.URL.Hostname()), a, outcome, status,
		cleanPGText(errText, 500), ms); dbErr != nil {
		log.Printf("egress log: %v", dbErr)
	}
	return resp, err
}

// cleanPGText removes NUL bytes, replaces invalid UTF-8, and when maxBytes > 0
// trims to at most maxBytes on a UTF-8 character boundary.
func cleanPGText(s string, maxBytes int) string {
	s = strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), "?")
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	for maxBytes > 0 && !utf8.RuneStart(s[maxBytes]) {
		maxBytes--
	}
	return s[:maxBytes]
}
