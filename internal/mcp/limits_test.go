package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
)

// A public server must not be able to send the app on to another host.
func TestRedirectsAreNotFollowed(t *testing.T) {
	var hits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer target.Close()
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()
	c := &Client{URL: redirector.URL, HTTP: NewHTTPClient(redirector.URL)}
	if _, err := c.ListTools(context.Background()); err == nil {
		t.Fatal("a redirect must be an error")
	}
	if hits.Load() != 0 {
		t.Fatal("the redirect target was contacted")
	}
}

func TestDialAllowed(t *testing.T) {
	ok := func(host, ip string) bool { return DialAllowed(host, netip.MustParseAddr(ip)) == nil }
	for _, c := range []struct {
		host, ip string
		want     bool
	}{
		{"mcp.example.com", "93.184.216.34", true},
		{"mcp.example.com", "10.0.0.5", true},   // private networks: allowed, for Compose and LAN servers
		{"mcp-server", "172.18.0.4", true},      // a Compose service name
		{"mcp.example.com", "127.0.0.1", false}, // rebinding to loopback
		{"mcp.example.com", "::ffff:127.0.0.1", false},
		{"mcp.example.com", "::1", false},
		{"localhost", "127.0.0.1", true}, // written by the owner
		{"127.0.0.1", "127.0.0.1", true},
		{"[::1]", "::1", true},
		{"mcp.example.com", "169.254.169.254", false}, // cloud metadata
		{"localhost", "169.254.169.254", false},
	} {
		if ok(c.host, c.ip) != c.want {
			t.Errorf("host %q ip %s: allowed=%v, want %v", c.host, c.ip, !c.want, c.want)
		}
	}
}

// catalogServer answers tools/list with n tools per page. endless: every page has a next cursor.
func catalogServer(t *testing.T, n int, endless bool) *Client {
	big := strings.Repeat("é", 5000) // 10 000 bytes, two bytes per character
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m struct {
			ID     *int   `json:"id"`
			Method string `json:"method"`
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
			result = map[string]any{}
		default:
			var tools []map[string]any
			for i := 0; i < n; i++ {
				tools = append(tools, map[string]any{"name": fmt.Sprintf("t%d", i), "description": big, "inputSchema": map[string]any{"type": "object"}})
			}
			tools = append(tools, map[string]any{"name": "huge", "inputSchema": map[string]any{"description": strings.Repeat("x", 100<<10)}})
			res := map[string]any{"tools": tools}
			if endless {
				res["nextCursor"] = "more"
			}
			result = res
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": *m.ID, "result": result})
	}))
	t.Cleanup(s.Close)
	return &Client{URL: s.URL, HTTP: NewHTTPClient(s.URL)}
}

// A catalog is bounded in the size of each description and schema.
func TestCatalogIsBounded(t *testing.T) {
	got, err := catalogServer(t, 100, false).ListTools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) > maxCatalogTool {
		t.Fatalf("%d tools kept", len(got))
	}
	for _, tl := range got {
		if len(tl.Description) > maxDescription || tl.Name == "huge" {
			t.Fatalf("%s: description %d bytes", tl.Name, len(tl.Description))
		}
		if strings.ContainsRune(tl.Description, '�') {
			t.Fatal("a description was cut inside a character")
		}
	}
}

// A list that does not fit is an error, never a partial list that would replace the cached tools.
func TestIncompleteDiscoveryIsAnError(t *testing.T) {
	if _, err := catalogServer(t, 300, false).ListTools(context.Background()); !errors.Is(err, errIncomplete) {
		t.Fatalf("more tools than the cap: %v", err)
	}
	if _, err := catalogServer(t, 1, true).ListTools(context.Background()); !errors.Is(err, errIncomplete) {
		t.Fatalf("a server that never stops paging: %v", err)
	}
}
