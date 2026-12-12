package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fake serves a minimal MCP endpoint; sse chooses the response encoding.
func fake(t *testing.T, sse bool, token string) *httptest.Server {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token != "" && r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "no", 401)
			return
		}
		var m struct {
			ID     *int            `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		json.NewDecoder(r.Body).Decode(&m)
		if m.ID == nil {
			w.WriteHeader(202)
			return
		}
		var result any
		switch m.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "s1")
			result = map[string]any{"protocolVersion": "2025-03-26"}
		case "tools/list":
			if r.Header.Get("Mcp-Session-Id") != "s1" {
				http.Error(w, "no session", 400)
				return
			}
			result = map[string]any{"tools": []map[string]any{{"name": "echo", "description": "Echoes", "inputSchema": map[string]any{"type": "object"}}}}
		case "tools/call":
			var p struct {
				Arguments map[string]string `json:"arguments"`
			}
			json.Unmarshal(m.Params, &p)
			result = map[string]any{"content": []map[string]any{{"type": "text", "text": "echo: " + p.Arguments["x"]}, {"type": "image"}}}
		}
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": *m.ID, "result": result})
		if sse {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}\n\nevent: message\ndata: %s\n\n", b)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(b)
	}))
	t.Cleanup(s.Close)
	return s
}

func TestListAndCallBothEncodings(t *testing.T) {
	for _, sse := range []bool{false, true} {
		s := fake(t, sse, "tok")
		c := &Client{URL: s.URL, Token: "tok", HTTP: http.DefaultClient}
		tools, err := c.ListTools(context.Background())
		if err != nil || len(tools) != 1 || tools[0].Name != "echo" {
			t.Fatalf("sse=%v: %v %v", sse, tools, err)
		}
		out, isErr, err := c.CallTool(context.Background(), "echo", json.RawMessage(`{"x":"hi"}`))
		if err != nil || isErr || !strings.Contains(out, "echo: hi") || !strings.Contains(out, "image content omitted") {
			t.Fatalf("sse=%v: %q %v %v", sse, out, isErr, err)
		}
	}
}

func TestOfflineAndAuthFailures(t *testing.T) {
	s := fake(t, false, "tok")
	if _, err := (&Client{URL: s.URL, Token: "wrong", HTTP: http.DefaultClient}).ListTools(context.Background()); err == nil {
		t.Fatal("wrong token must fail")
	}
	url := s.URL
	s.Close()
	if _, err := (&Client{URL: url, HTTP: http.DefaultClient}).ListTools(context.Background()); err == nil {
		t.Fatal("offline server must fail")
	}
}
