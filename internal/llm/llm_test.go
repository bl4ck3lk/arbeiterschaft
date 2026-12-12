package llm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Recorded streams (trimmed from real provider output shapes).
const openaiText = `data: {"choices":[{"delta":{"role":"assistant","content":""}}]}

data: {"choices":[{"delta":{"content":"Hel"}}]}

data: {"choices":[{"delta":{"content":"lo"}}]}

data: {"choices":[{"delta":{},"finish_reason":"stop"}]}

data: {"choices":[],"usage":{"prompt_tokens":12,"completion_tokens":3}}

data: [DONE]

`

const openaiTool = `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_a","function":{"name":"ping","arguments":""}}]}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"x\":"}}]}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"1}"}}]}}]}

data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}

data: [DONE]

`

const openaiCut = `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_a","function":{"name":"ping","arguments":"{\"x\":"}}]}}]}

`

const anthropicText = `event: message_start
data: {"type":"message_start","message":{"usage":{"input_tokens":25,"output_tokens":1}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: ping
data: {"type":"ping"}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hi "}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"there"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":7}}

event: message_stop
data: {"type":"message_stop"}

`

const anthropicTool = `event: message_start
data: {"type":"message_start","message":{"usage":{"input_tokens":30}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"tu_1","name":"ping","input":{}}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"x\":"}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"1}"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":9}}

event: message_stop
data: {"type":"message_stop"}

`

const anthropicCut = `event: message_start
data: {"type":"message_start","message":{"usage":{"input_tokens":30}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"tu_1","name":"ping","input":{}}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"x\":"}}

`

const anthropicErr = `event: error
data: {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}

`

func serve(t *testing.T, status int, body string, check func(*http.Request)) *httptest.Server {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if check != nil {
			check(r)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	t.Cleanup(s.Close)
	return s
}

func run(t *testing.T, format string, s *httptest.Server) (*Response, string, error) {
	c, err := New(Config{Format: format, BaseURL: s.URL, Key: "k", IdleTimeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	var streamed strings.Builder
	r, err := c.Stream(context.Background(), Request{Model: "m", System: "sys",
		Messages: []Message{{Role: "user", Text: "hi"}},
		Tools:    []ToolDef{{Name: "ping", Description: "d", Schema: []byte(`{"type":"object"}`)}}},
		func(s string) { streamed.WriteString(s) })
	return r, streamed.String(), err
}

func TestOpenAI(t *testing.T) {
	s := serve(t, 200, openaiText, func(r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer k" {
			t.Errorf("bad request %s %v", r.URL.Path, r.Header)
		}
	})
	r, streamed, err := run(t, "openai", s)
	if err != nil || r.Text != "Hello" || streamed != "Hello" || r.Usage == nil || r.Usage.Input != 12 || r.Usage.Output != 3 {
		t.Fatalf("%+v %q %v", r, streamed, err)
	}
	r, _, err = run(t, "openai", serve(t, 200, openaiTool, nil))
	if err != nil || len(r.ToolCalls) != 1 || r.ToolCalls[0].Name != "ping" || string(r.ToolCalls[0].Args) != `{"x":1}` {
		t.Fatalf("%+v %v", r, err)
	}
	if r.Usage != nil {
		t.Error("usage must be nil when the stream carries none")
	}
}

func TestAnthropic(t *testing.T) {
	s := serve(t, 200, anthropicText, func(r *http.Request) {
		if r.URL.Path != "/v1/messages" || r.Header.Get("x-api-key") != "k" || r.Header.Get("anthropic-version") == "" {
			t.Errorf("bad request %s %v", r.URL.Path, r.Header)
		}
	})
	r, streamed, err := run(t, "anthropic", s)
	if err != nil || r.Text != "Hi there" || streamed != "Hi there" || r.Usage == nil || r.Usage.Input != 25 || r.Usage.Output != 7 {
		t.Fatalf("%+v %q %v", r, streamed, err)
	}
	r, _, err = run(t, "anthropic", serve(t, 200, anthropicTool, nil))
	if err != nil || len(r.ToolCalls) != 1 || r.ToolCalls[0].ID != "tu_1" || string(r.ToolCalls[0].Args) != `{"x":1}` {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestErrorClasses(t *testing.T) {
	for _, f := range []string{"openai", "anthropic"} {
		for status, want := range map[int]struct {
			kind  string
			retry bool
		}{401: {"auth", false}, 403: {"auth", false}, 429: {"rate_limit", true}, 500: {"server", true},
			503: {"server", true}, 529: {"server", true}, 400: {"bad_request", false}, 404: {"bad_request", false}} {
			_, _, err := run(t, f, serve(t, status, `{"error":"x"}`, nil))
			var e *Error
			if !errors.As(err, &e) || e.Kind != want.kind || e.Retryable != want.retry {
				t.Errorf("%s %d: %v", f, status, err)
			}
		}
	}
}

func TestStreamCutInsideToolCallIsRetryable(t *testing.T) {
	for f, body := range map[string]string{"openai": openaiCut, "anthropic": anthropicCut} {
		r, _, err := run(t, f, serve(t, 200, body, nil))
		if r != nil || !IsRetryable(err) {
			t.Errorf("%s: %+v %v", f, r, err)
		}
	}
	if _, _, err := run(t, "anthropic", serve(t, 200, anthropicErr, nil)); !IsRetryable(err) {
		t.Errorf("overloaded event: %v", err)
	}
}

func TestStreamWithoutUsage(t *testing.T) {
	noUsage := strings.Replace(openaiText, `data: {"choices":[],"usage":{"prompt_tokens":12,"completion_tokens":3}}`+"\n\n", "", 1)
	r, _, err := run(t, "openai", serve(t, 200, noUsage, nil))
	if err != nil || r.Usage != nil || r.Text != "Hello" {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestIdleTimeoutAndLongStream(t *testing.T) {
	silent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer silent.Close()
	c, _ := New(Config{Format: "openai", BaseURL: silent.URL, IdleTimeout: 200 * time.Millisecond})
	_, err := c.Stream(context.Background(), Request{Model: "m"}, nil)
	var e *Error
	if !errors.As(err, &e) || e.Kind != "idle" || !e.Retryable {
		t.Fatalf("idle: %v", err)
	}

	// A stream that keeps delivering is not cut, even past the idle limit in total.
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for i := 0; i < 6; i++ {
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n\n")
			w.(http.Flusher).Flush()
			time.Sleep(100 * time.Millisecond)
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
	}))
	defer slow.Close()
	c, _ = New(Config{Format: "openai", BaseURL: slow.URL, IdleTimeout: 300 * time.Millisecond})
	r, err := c.Stream(context.Background(), Request{Model: "m"}, nil)
	if err != nil || r.Text != "xxxxxx" {
		t.Fatalf("long stream: %+v %v", r, err)
	}
}

func TestCancelClosesConnection(t *testing.T) {
	closed := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(closed)
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	c, _ := New(Config{Format: "anthropic", BaseURL: srv.URL})
	go func() { time.Sleep(100 * time.Millisecond); cancel() }()
	if _, err := c.Stream(ctx, Request{Model: "m"}, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("server never saw the connection close")
	}
}

func TestScriptedStreamsLikeAdapters(t *testing.T) {
	s := &Scripted{Steps: []Step{{Text: "a b c", Usage: &Usage{1, 2}}, {Text: "x y z", CutAfter: 2}}}
	var got strings.Builder
	r, err := s.Stream(context.Background(), Request{}, func(x string) { got.WriteString(x) })
	if err != nil || r.Text != "a b c" || got.String() != "a b c" {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := s.Stream(context.Background(), Request{}, nil); !IsRetryable(err) {
		t.Fatalf("cut: %v", err)
	}
}

func TestSafeClientBlocksLinkLocalAfterResolution(t *testing.T) {
	c := SafeClient()
	c.Timeout = 2 * time.Second
	if _, err := c.Get("http://169.254.169.254/latest/meta-data"); err == nil || !strings.Contains(err.Error(), "blocked address") {
		t.Fatalf("metadata address must be refused: %v", err)
	}
	if _, err := c.Get("http://[::ffff:169.254.169.254]/"); err == nil || !strings.Contains(err.Error(), "blocked address") {
		t.Fatalf("mapped address must be refused: %v", err)
	}
	for _, u := range []string{"http://100.100.100.200/", "http://[fd00:ec2::254]/", "http://192.0.0.192/", "http://0.0.0.0:1/"} {
		if _, err := c.Get(u); err == nil || !strings.Contains(err.Error(), "blocked address") {
			t.Errorf("%s must be refused: %v", u, err)
		}
	}
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	if _, err := SafeClient().Get("http://169.254.169.254/"); err == nil || !strings.Contains(err.Error(), "blocked address") {
		t.Errorf("proxy variables must not bypass the check: %v", err)
	}
	ok := serve(t, 200, "x", nil) // loopback stays allowed
	if resp, err := c.Get(ok.URL); err != nil {
		t.Fatal(err)
	} else {
		resp.Body.Close()
	}
}
