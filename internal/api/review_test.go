package api_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bl4ck3lk/arbeiterschaft/internal/api"
	"github.com/bl4ck3lk/arbeiterschaft/internal/llm"
)

func TestUpdatingAMissingProfileIsNotFound(t *testing.T) {
	e := setup(t)
	_, c := e.call("POST", "/api/connections", map[string]any{"name": "o", "api_format": "openai", "base_url": "https://api.openai.com", "key": "sk-1"})
	cid := c["id"]
	if code, _ := e.call("PUT", "/api/profiles/999999", map[string]any{"name": "p", "connection_id": cid, "model": "m"}); code != 404 {
		t.Fatalf("PUT on a missing profile: %d", code)
	}
}

func TestKeylessConnectionCanChangeBaseURL(t *testing.T) {
	e := setup(t)
	code, c := e.call("POST", "/api/connections", map[string]any{"name": "local", "api_format": "openai", "base_url": "http://127.0.0.1:11434"})
	if code != 201 {
		t.Fatal(code)
	}
	id := itoa(int64(c["id"].(float64)))
	if code, _ := e.call("PUT", "/api/connections/"+id, map[string]any{"name": "local", "base_url": "http://127.0.0.1:8080"}); code != 200 {
		t.Fatalf("a connection with no stored key has nothing to carry along: %d", code)
	}
}

// An open event stream ends when its session is revoked.
func TestStreamClosesWhenTheSessionIsRevoked(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.script.Steps = []llm.Step{{Text: "slow", Delay: 30 * time.Second}}
	_, out := e.call("POST", "/api/tasks", map[string]any{"input": "go"})
	id := out["id"].(string)
	var revoked atomic.Bool
	srv := httptest.NewServer((&api.API{RT: e.rt, SessionLive: func(*http.Request) bool { return !revoked.Load() }}).Handler())
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/api/tasks/" + id + "/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	done := make(chan struct{})
	go func() { io.Copy(io.Discard, resp.Body); close(done) }()
	select {
	case <-done:
		t.Fatal("the stream ended while the session was live")
	case <-time.After(300 * time.Millisecond):
	}
	revoked.Store(true)
	select {
	case <-done:
	case <-time.After(6 * time.Second):
		t.Fatal("the stream stayed open after the session was revoked")
	}
}

// Text with a NUL or a multibyte character at the cut still saves, and the task completes.
func TestNULInAnswerAndLongMultibyteTitleStillSave(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.script.Steps = []llm.Step{{Text: "a\x00b"}}
	input := strings.Repeat("界", 40) // 120 bytes: the 80-byte cut falls inside a character
	code, out := e.call("POST", "/api/tasks", map[string]any{"input": input})
	if code != 201 && code != 200 {
		t.Fatalf("create: %d %v", code, out)
	}
	id := out["id"].(string)
	e.rt.Wait()
	_, task := e.call("GET", "/api/tasks/"+id, nil)
	tk := task["task"].(map[string]any)
	if tk["status"] != "completed" {
		t.Fatalf("status %v", tk["status"])
	}
	if title := tk["title"].(string); len(title) > 80 || strings.ToValidUTF8(title, "") != title {
		t.Fatalf("title %q", title)
	}
}
