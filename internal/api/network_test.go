package api_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bl4ck3lk/arbeiterschaft/internal/llm"
	"github.com/bl4ck3lk/arbeiterschaft/internal/tools"
)

func TestNetworkListsWebFetchRequestsOfATask(t *testing.T) {
	e := setup(t)
	e.configure("")
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("page text")) }))
	defer page.Close()
	// The test page is on loopback, so the fetch client here skips the public-address check.
	(&tools.WebTools{Registry: e.rt.Tools, FetchHTTP: &http.Client{}}).Register()
	e.setAgent("---\ntools: [web_fetch]\nrules:\n  - {tool: web_fetch, decision: allow}\n---\nUse tools.")
	e.script.Steps = []llm.Step{
		toolStep("web_fetch", `{"url":"`+page.URL+`/a?q=1"}`),
		toolStep("web_fetch", `{"url":"`+page.URL+`/b"}`),
		{Text: "done"},
	}
	id := e.start("go")
	e.rt.Wait()
	inv, _ := e.invocation(id, "succeeded")

	code, out := e.call("GET", "/api/network?task="+id, nil)
	reqs, _ := out["requests"].([]any)
	if code != 200 || len(reqs) != 2 {
		t.Fatalf("network: %d %v", code, out)
	}
	first := reqs[1].(map[string]any)
	latest := reqs[0].(map[string]any)
	if latest["task"] != id || latest["invocation"] != float64(inv) || latest["tool"] != "web_fetch" || latest["url"] != page.URL+"/b" ||
		latest["host"] != "127.0.0.1" || latest["outcome"] != "response" || latest["status"] != float64(200) || !strings.HasPrefix(latest["address"].(string), "127.0.0.1:") {
		t.Fatalf("latest row: %v", latest)
	}
	if first["url"] != page.URL+"/a?q=1" {
		t.Fatalf("first row: %v", first)
	}
	hosts, _ := out["hosts"].([]any)
	if len(hosts) != 1 || hosts[0].(map[string]any)["host"] != "127.0.0.1" || hosts[0].(map[string]any)["requests"] != float64(2) {
		t.Fatalf("hosts: %v", hosts)
	}

	// Pagination returns older rows before the given row ID.
	code, paged := e.call("GET", fmt.Sprintf("/api/network?limit=1&before=%.0f", latest["id"].(float64)), nil)
	preqs, _ := paged["requests"].([]any)
	if code != 200 || len(preqs) != 1 || preqs[0].(map[string]any)["id"] != first["id"] {
		t.Fatalf("paged: %d %v", code, paged)
	}

	// Host filter trims whitespace and matches case-insensitively.
	if _, err := e.rt.DB.Exec(context.Background(), `INSERT INTO egress_log (tool, method, url, host, outcome, status, duration_ms)
		VALUES ('web_fetch','GET','https://example.com/','example.com','response',200,5)`); err != nil {
		t.Fatal(err)
	}
	if code, out := e.call("GET", "/api/network?host=%20Example.COM%20", nil); code != 200 || len(out["requests"].([]any)) != 1 || len(out["hosts"].([]any)) != 1 {
		t.Fatalf("case-insensitive host filter: %d %v", code, out)
	}

	// Filters that match nothing return empty lists, not null.
	if code, out := e.call("GET", "/api/network?host=other.example", nil); code != 200 || len(out["requests"].([]any)) != 0 || len(out["hosts"].([]any)) != 0 {
		t.Fatalf("host filter: %d %v", code, out)
	}
	if code, out := e.call("GET", "/api/network?outcome=refused", nil); code != 200 || len(out["requests"].([]any)) != 0 {
		t.Fatalf("outcome filter: %d %v", code, out)
	}
	for _, bad := range []string{"outcome=nope", "before=-1", "limit=0", "limit=501"} {
		if code, _ := e.call("GET", "/api/network?"+bad, nil); code != 400 {
			t.Errorf("%s: want 400, got %d", bad, code)
		}
	}
}
