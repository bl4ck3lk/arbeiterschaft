package llm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A provider that never sends response headers fails by the idle limit.
func TestIdleLimitCoversTheWaitForHeaders(t *testing.T) {
	release := make(chan struct{})
	hang := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-release }))
	defer hang.Close()
	defer close(release)
	c, _ := New(Config{Format: "openai", BaseURL: hang.URL, IdleTimeout: 200 * time.Millisecond})
	start := time.Now()
	_, err := c.Stream(context.Background(), Request{Model: "m"}, nil)
	var e *Error
	if !errors.As(err, &e) || e.Kind != "idle" || !e.Retryable || time.Since(start) > 3*time.Second {
		t.Fatalf("%v after %v", err, time.Since(start))
	}
}

// A redirect is not followed, so the API key never reaches another origin.
func TestRedirectIsNotFollowed(t *testing.T) {
	var leaked bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked = r.Header.Get("x-api-key") != "" || r.Header.Get("Authorization") != ""
	}))
	defer other.Close()
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer redir.Close()
	for _, format := range []string{"anthropic", "openai"} {
		if _, _, err := run(t, format, redir); err == nil {
			t.Fatalf("%s: a redirect must fail the call", format)
		}
	}
	if leaked {
		t.Fatal("the key followed the redirect")
	}
}

// The terminal marker ends the call even when the server keeps the body open.
func TestTerminalMarkerEndsTheCallWithoutEOF(t *testing.T) {
	for format, body := range map[string]string{"openai": openaiText, "anthropic": anthropicText} {
		want := map[string]string{"openai": "Hello", "anthropic": "Hi there"}[format]
		release := make(chan struct{})
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, body)
			w.(http.Flusher).Flush()
			<-release // never closes the body until the test ends
		}))
		c, _ := New(Config{Format: format, BaseURL: s.URL, IdleTimeout: 5 * time.Second})
		start := time.Now()
		r, err := c.Stream(context.Background(), Request{Model: "m"}, nil)
		close(release)
		s.Close()
		if err != nil || r.Text != want || time.Since(start) > 2*time.Second {
			t.Fatalf("%s: %+v %v after %v", format, r, err, time.Since(start))
		}
	}
}

func TestAnthropicStreamWithoutUsageReportsNone(t *testing.T) {
	body := strings.NewReplacer(`"message":{"usage":{"input_tokens":25,"output_tokens":1}}`, `"message":{}`).Replace(anthropicText)
	body = strings.Replace(body, `,"usage":{"output_tokens":7}`, "", 1)
	r, _, err := run(t, "anthropic", serve(t, 200, body, nil))
	if err != nil || r.Usage != nil {
		t.Fatalf("usage must be unknown: %+v %v", r.Usage, err)
	}
}

// A wrap-up request keeps the tool definitions, because the history holds tool calls, and forbids new calls.
func TestNoToolsKeepsDefinitionsAndForbidsCalls(t *testing.T) {
	for _, format := range []string{"openai", "anthropic"} {
		var body string
		s := serve(t, 200, map[string]string{"openai": openaiText, "anthropic": anthropicText}[format], func(r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			body = string(b)
		})
		c, _ := New(Config{Format: format, BaseURL: s.URL, IdleTimeout: 2 * time.Second})
		_, err := c.Stream(context.Background(), Request{Model: "m", NoTools: true, Messages: []Message{{Role: "user", Text: "hi"}},
			Tools: []ToolDef{{Name: "ping", Description: "d", Schema: []byte(`{"type":"object"}`)}}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]string{"openai": `"tool_choice":"none"`, "anthropic": `"tool_choice":{"type":"none"}`}[format]
		if !strings.Contains(body, `"ping"`) || !strings.Contains(body, want) {
			t.Fatalf("%s: %s", format, body)
		}
	}
}
