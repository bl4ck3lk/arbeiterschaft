// Package llm adapts OpenAI Chat Completions and Anthropic Messages streams.
package llm

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

type ToolDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Schema      json.RawMessage `json:"schema"`
}

type ToolCall struct {
	ID   string          `json:"id"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

// Message roles: "user", "assistant", "tool". An assistant message may carry
// tool calls. A tool message answers one call by ToolCallID.
type Message struct {
	Role       string     `json:"role"`
	Text       string     `json:"text,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

// Question is one typed decision query for a System One decision model.
type Question struct {
	Type         string `yaml:"type" json:"type"`                             // choice | score | noul
	Instructions string `yaml:"instructions" json:"instructions"`
	Criteria     any    `yaml:"criteria,omitempty" json:"criteria,omitempty"` // map[string]string (choice) or []string (score)
}

type Request struct {
	Model     string
	System    string
	Messages  []Message
	Tools     []ToolDef
	Questions map[string]Question
	MaxTokens int
	// NoTools keeps the tool definitions in the request, because earlier turns used tools and providers
	// then require them, but tells the model not to call any.
	NoTools bool
}

type Usage struct {
	Input  int `json:"input"`
	Output int `json:"output"`
}

type Response struct {
	Text      string
	ToolCalls []ToolCall
	Usage     *Usage // nil when the provider reported none
}

// Error classifies a provider failure.
type Error struct {
	Retryable bool
	Status    int
	Kind      string // auth, rate_limit, server, bad_request, stream, idle
	Msg       string
}

func (e *Error) Error() string { return fmt.Sprintf("%s: %s", e.Kind, e.Msg) }

// IsRetryable reports whether err is a retryable provider error.
func IsRetryable(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Retryable
}

// Client streams one model call. onText receives text deltas as they arrive.
// Cancelling ctx closes the connection.
type Client interface {
	Stream(ctx context.Context, req Request, onText func(string)) (*Response, error)
}

// Config describes a connection.
type Config struct {
	Format      string // openai | anthropic | scripted
	BaseURL     string // without /v1
	Key         string
	IdleTimeout time.Duration
	HTTP        *http.Client
}

// New builds a client for the connection's API format.
func New(c Config) (Client, error) {
	if c.IdleTimeout == 0 {
		c.IdleTimeout = 60 * time.Second
	}
	if c.HTTP == nil {
		c.HTTP = SafeClient() // no total timeout: only idle time is limited
	}
	c.BaseURL = strings.TrimRight(c.BaseURL, "/")
	switch c.Format {
	case "scripted":
		return Echo{}, nil
	case "openai":
		return &openai{c}, nil
	case "anthropic":
		return &anthropic{c}, nil
	case "systemone":
		return &systemone{c}, nil
	}
	return nil, fmt.Errorf("unsupported API format %q", c.Format)
}

func classify(status int, body string) *Error {
	body = strings.TrimSpace(body)
	if len(body) > 300 {
		body = body[:300]
	}
	e := &Error{Status: status, Msg: fmt.Sprintf("HTTP %d: %s", status, body)}
	switch {
	case status == 401 || status == 403:
		e.Kind = "auth"
	case status == 429:
		e.Kind, e.Retryable = "rate_limit", true
	case status == 408 || status == 409 || status >= 500:
		e.Kind, e.Retryable = "server", true
	default:
		e.Kind = "bad_request"
	}
	return e
}

// post sends the request and returns the open response body for streaming.
func post(ctx context.Context, cancel context.CancelFunc, c Config, url string, hdr map[string]string, body any) (*http.Response, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	r, err := http.NewRequestWithContext(ctx, "POST", url, strings.NewReader(string(b)))
	if err != nil {
		return nil, err
	}
	r.Header.Set("Content-Type", "application/json")
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	// The idle limit also covers the wait for response headers, and for an error body.
	var idled atomic.Bool
	t := time.AfterFunc(c.IdleTimeout, func() { idled.Store(true); cancel() })
	defer t.Stop()
	resp, err := c.HTTP.Do(r)
	if err != nil {
		if idled.Load() {
			return nil, &Error{Retryable: true, Kind: "idle", Msg: "the provider sent no response in time"}
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &Error{Retryable: true, Kind: "server", Msg: "connection failed: " + err.Error()}
	}
	if resp.StatusCode/100 != 2 {
		defer resp.Body.Close()
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return nil, classify(resp.StatusCode, string(msg))
	}
	t.Stop() // from here readSSE owns the idle timer
	return resp, nil
}

// errStop ends readSSE successfully before the body reaches EOF.
var errStop = errors.New("stop reading")

// readSSE parses server-sent events. A stream that stays silent longer than
// idle fails; a stream that keeps delivering is never cut by total duration.
func readSSE(ctx context.Context, body io.Reader, idle time.Duration, cancel context.CancelFunc,
	fn func(event, data string) error) error {
	var idled atomic.Bool
	t := time.AfterFunc(idle, func() { idled.Store(true); cancel() })
	defer t.Stop()
	rd := bufio.NewReaderSize(body, 64*1024)
	var event string
	var data []string
	for {
		line, err := rd.ReadString('\n')
		t.Reset(idle)
		if err != nil {
			switch {
			case idled.Load():
				return &Error{Retryable: true, Kind: "idle", Msg: "stream was silent for too long"}
			case ctx.Err() != nil:
				return ctx.Err()
			case errors.Is(err, io.EOF):
				return nil
			}
			return &Error{Retryable: true, Kind: "stream", Msg: "stream broke: " + err.Error()}
		}
		line = strings.TrimRight(line, "\r\n")
		switch {
		case line == "":
			if len(data) > 0 {
				if err := fn(event, strings.Join(data, "\n")); err != nil {
					if errors.Is(err, errStop) {
						return nil
					}
					return err
				}
			}
			event, data = "", nil
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(line[6:])
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
}

func truncated(what string) error {
	return &Error{Retryable: true, Kind: "stream", Msg: "stream ended before completion (" + what + ")"}
}

var denied = []netip.Prefix{
	netip.MustParsePrefix("100.100.100.200/32"), // Alibaba Cloud metadata
	netip.MustParsePrefix("192.0.0.192/32"),     // Oracle Cloud metadata
	netip.MustParsePrefix("fd00:ec2::254/128"),  // AWS IPv6 metadata
}

// BlockedAddr reports whether a provider connection to ip is refused:
// link-local (169.254/16, fe80::/10), unspecified, multicast, and known
// cloud metadata addresses. Loopback and private networks stay allowed,
// because local model servers are legitimate.
func BlockedAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	for _, p := range denied {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// SafeClient returns an HTTP client that refuses to connect to blocked
// addresses after DNS resolution, whatever the hostname or address encoding
// was. It never uses a proxy from the environment: a proxy would receive the
// dial instead of the real target and bypass the check.
func SafeClient() *http.Client {
	d := &net.Dialer{Control: func(_, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return err
		}
		if ip, err := netip.ParseAddr(host); err == nil && BlockedAddr(ip) {
			return fmt.Errorf("connection to blocked address %s is not allowed", host)
		}
		return nil
	}}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	t.DialContext = d.DialContext
	// A provider endpoint has no reason to redirect. Following one would send the API key onward.
	return &http.Client{Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
