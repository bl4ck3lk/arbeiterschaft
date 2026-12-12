package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/bl4ck3lk/arbeiterschaft/internal/llm"
	"github.com/bl4ck3lk/arbeiterschaft/internal/policy"
	"github.com/bl4ck3lk/arbeiterschaft/internal/tools"
)

// withWebTools registers stand-ins with the built-in identities and defaults.
func (e *env) withWebTools() *recorder {
	rec := &recorder{}
	e.rt.Tools.Register(&tools.Tool{Identity: "web_search", Default: policy.Allow, Schema: json.RawMessage(`{"type":"object"}`),
		Call: func(ctx context.Context, args json.RawMessage) (string, bool, error) {
			return "1. Recalls\nhttps://tc.example/recalls\nTransport notice", false, nil
		}})
	e.rt.Tools.Register(&tools.Tool{Identity: "web_fetch", Default: policy.Ask, Schema: json.RawMessage(`{"type":"object"}`),
		Call: func(ctx context.Context, args json.RawMessage) (string, bool, error) {
			rec.mu.Lock()
			rec.calls = append(rec.calls, string(args))
			rec.mu.Unlock()
			return "page", false, nil
		}})
	return rec
}

func (e *env) lastSource(taskID string) (status, source string) {
	e.rt.DB.QueryRow(context.Background(), `SELECT status, decision_source FROM tool_invocations
		WHERE task_id=$1 AND tool='web_fetch' ORDER BY id DESC LIMIT 1`, taskID).Scan(&status, &source)
	return
}

func TestFetchOfSearchResultOrOwnerURLRunsWithoutApproval(t *testing.T) {
	for _, tc := range []struct {
		name, input, rules, url, wantStatus, wantSource string
	}{
		{"search result on a new host", "find recalls", "", "https://tc.example/recalls", "pending", "tool_default"},
		{"owner message", "summarize https://news.example/a.", "", "https://news.example/a", "succeeded", "owner_message"},
		{"owner markdown link with parens", "read [fn](https://en.wikipedia.org/wiki/Function_(mathematics))", "", "https://en.wikipedia.org/wiki/Function_(mathematics)", "succeeded", "owner_message"},
		{"changed query string", "find recalls", "", "https://tc.example/recalls?d=secret", "pending", "tool_default"},
		{"URL only in a page", "find recalls", "", "https://evil.example/?d=secret", "pending", "tool_default"},
		{"owner ask rule wins", "find recalls", "rules:\n  - {tool: web_fetch, decision: ask}\n", "https://tc.example/recalls", "pending", "rule"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			e.configure("")
			rec := e.withWebTools()
			e.setAgent("---\ntools: [web_search, web_fetch]\n" + tc.rules + "---\nResearch.")
			e.script.Steps = []llm.Step{toolStep("web_search", `{"query":"recalls"}`),
				{ToolCalls: []llm.ToolCall{{ID: "c2", Name: "web_fetch", Args: json.RawMessage(`{"url":"` + tc.url + `"}`)}}},
				{Text: "done"}}
			id := e.start(tc.input)
			if tc.wantStatus == "pending" {
				e.invocation(id, "pending")
			} else {
				e.rt.Wait()
			}
			status, source := e.lastSource(id)
			if status != tc.wantStatus || source != tc.wantSource {
				t.Fatalf("got %s/%s, want %s/%s", status, source, tc.wantStatus, tc.wantSource)
			}
			if want := map[bool]int{true: 1, false: 0}[tc.wantStatus == "succeeded"]; rec.n() != want {
				t.Fatalf("fetch dispatched %d times, want %d", rec.n(), want)
			}
			if tc.wantStatus == "pending" {
				e.call("POST", "/api/tasks/"+id+"/cancel", nil)
				e.rt.Wait()
			}
		})
	}
}

func TestSearchResultFetchRunsAfterOwnerApprovedItsHost(t *testing.T) {
	e := setup(t)
	e.configure("")
	rec := e.withWebTools()
	e.setAgent("---\ntools: [web_search, web_fetch]\n---\nResearch.")
	fetch := func(id, url string) llm.Step {
		return llm.Step{ToolCalls: []llm.ToolCall{{ID: id, Name: "web_fetch", Args: json.RawMessage(`{"url":"` + url + `"}`)}}}
	}
	e.script.Steps = []llm.Step{toolStep("web_search", `{"query":"recalls"}`),
		fetch("c2", "https://TC.example/other"),   // the owner approves this host once
		fetch("c3", "https://tc.example/recalls"), // a search result on that host: no prompt
		fetch("c4", "https://evil.example/?d=x"),  // another host: asks again
		{Text: "done"}}
	id := e.start("find recalls")
	inv, hash := e.invocation(id, "pending")
	if code, out := e.call("POST", fmt.Sprintf("/api/invocations/%d/decide", inv), map[string]any{"decision": "approve", "args_sha256": hash}); code != 200 {
		t.Fatalf("approve: %d %v", code, out)
	}
	e.invocation(id, "pending") // the evil.example fetch
	rows, _ := e.rt.DB.Query(context.Background(), `SELECT args->>'url', status, decision_source FROM tool_invocations
		WHERE task_id=$1 AND tool='web_fetch' ORDER BY id`, id)
	var got []string
	for rows.Next() {
		var u, st, src string
		rows.Scan(&u, &st, &src)
		got = append(got, u+" "+st+" "+src)
	}
	rows.Close()
	want := []string{"https://TC.example/other succeeded owner", "https://tc.example/recalls succeeded search_result",
		"https://evil.example/?d=x pending tool_default"}
	if fmt.Sprint(got) != fmt.Sprint(want) || rec.n() != 2 {
		t.Fatalf("got %q (dispatched %d), want %q", got, rec.n(), want)
	}
	e.call("POST", "/api/tasks/"+id+"/cancel", nil)
	e.rt.Wait()
}

func TestDeniedFetchDoesNotApproveHostForSearchResults(t *testing.T) {
	e := setup(t)
	e.configure("")
	rec := e.withWebTools()
	e.setAgent("---\ntools: [web_search, web_fetch]\n---\nResearch.")
	fetch := func(id, url string) llm.Step {
		return llm.Step{ToolCalls: []llm.ToolCall{{ID: id, Name: "web_fetch", Args: json.RawMessage(`{"url":"` + url + `"}`)}}}
	}
	e.script.Steps = []llm.Step{toolStep("web_search", `{"query":"recalls"}`),
		fetch("c2", "https://tc.example/other"),
		fetch("c3", "https://tc.example/recalls"),
		{Text: "done"}}
	id := e.start("find recalls")
	inv, hash := e.invocation(id, "pending")
	if code, out := e.call("POST", fmt.Sprintf("/api/invocations/%d/decide", inv), map[string]any{"decision": "deny", "args_sha256": hash}); code != 200 {
		t.Fatalf("deny: %d %v", code, out)
	}
	e.invocation(id, "pending") // search result on the denied host must still ask
	status, source := e.lastSource(id)
	if status != "pending" || source != "tool_default" || rec.n() != 0 {
		t.Fatalf("got %s/%s (dispatched %d), want pending/tool_default (0)", status, source, rec.n())
	}
	e.call("POST", "/api/tasks/"+id+"/cancel", nil)
	e.rt.Wait()
}
