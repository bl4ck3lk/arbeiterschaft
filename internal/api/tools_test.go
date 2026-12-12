package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bl4ck3lk/arbeiterschaft/internal/api"
	"github.com/bl4ck3lk/arbeiterschaft/internal/auth"
	"github.com/bl4ck3lk/arbeiterschaft/internal/defs"
	"github.com/bl4ck3lk/arbeiterschaft/internal/llm"
	"github.com/bl4ck3lk/arbeiterschaft/internal/policy"
	"github.com/bl4ck3lk/arbeiterschaft/internal/server"
	"github.com/bl4ck3lk/arbeiterschaft/internal/tools"
	"testing/fstest"
)

// recorder is the recording test tool.
type recorder struct {
	mu    sync.Mutex
	calls []string
}

func (r *recorder) n() int { r.mu.Lock(); defer r.mu.Unlock(); return len(r.calls) }

func (e *env) withTool(def policy.Decision) *recorder {
	rec := &recorder{}
	e.rt.Tools.Register(&tools.Tool{Identity: "rec", Description: "records", Default: def, ArgvField: "argv",
		Schema: json.RawMessage(`{"type":"object"}`),
		Call: func(ctx context.Context, args json.RawMessage) (string, bool, error) {
			rec.mu.Lock()
			rec.calls = append(rec.calls, string(args))
			rec.mu.Unlock()
			return "ok: " + string(args), false, nil
		}})
	return rec
}

func (e *env) setAgent(body string) {
	ctx := context.Background()
	rev, _, _ := defs.CurrentBody(ctx, e.rt.DB, "agent", "main")
	if _, err := defs.Save(ctx, e.rt.DB, "agent", "main", body, "test", rev); err != nil {
		e.t.Fatal(err)
	}
}

func toolStep(name, args string) llm.Step {
	return llm.Step{ToolCalls: []llm.ToolCall{{ID: "c1", Name: name, Args: json.RawMessage(args)}}}
}

func (e *env) invocation(taskID string, wantStatus string) (id int64, hash string) {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var st string
		err := e.rt.DB.QueryRow(context.Background(), `SELECT id, status, args_sha256 FROM tool_invocations WHERE task_id=$1 ORDER BY id DESC LIMIT 1`, taskID).Scan(&id, &st, &hash)
		if err == nil && st == wantStatus {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	e.t.Fatalf("no invocation reached %s", wantStatus)
	return
}

func (e *env) start(input string) string {
	code, out := e.call("POST", "/api/tasks", map[string]any{"input": input})
	if code != 201 {
		e.t.Fatalf("start: %d %v", code, out)
	}
	return out["id"].(string)
}

func lastToolMessage(e *env, call int) string {
	msgs := e.script.Calls[call].Messages
	return msgs[len(msgs)-1].Text
}

func TestBlockedCallIsNotDispatched(t *testing.T) {
	e := setup(t)
	e.configure("")
	rec := e.withTool(policy.Allow)
	e.setAgent("---\ntools: [rec]\nrules:\n  - {tool: rec, decision: block, args: {path: {regex: '/etc/.*'}}}\n---\nUse tools.")
	e.script.Steps = []llm.Step{toolStep("rec", `{"path":"/etc/shadow"}`), {Text: "done"}}
	id := e.start("go")
	e.rt.Wait()
	var st, src, rule string
	e.rt.DB.QueryRow(context.Background(), `SELECT status, decision_source, rule::text FROM tool_invocations WHERE task_id=$1`, id).Scan(&st, &src, &rule)
	if rec.n() != 0 || st != "blocked" || src != "rule" || !strings.Contains(rule, "/etc/.*") {
		t.Fatalf("calls=%d status=%s source=%s rule=%s", rec.n(), st, src, rule)
	}
	if !strings.Contains(lastToolMessage(e, 1), "blocked by policy") {
		t.Fatal("the agent must be told the call was blocked")
	}
}

func TestAskPendsThenApprovalDispatchesExactArguments(t *testing.T) {
	e := setup(t)
	e.configure("")
	rec := e.withTool(policy.Allow)
	e.setAgent("---\ntools: [rec]\nrules:\n  - {tool: rec, decision: ask}\n---\nUse tools.")
	e.script.Steps = []llm.Step{toolStep("rec", `{"path":"/tmp/a","n":1}`), {Text: "done"}}
	id := e.start("go")
	inv, hash := e.invocation(id, "pending")
	time.Sleep(150 * time.Millisecond)
	if rec.n() != 0 {
		t.Fatal("a pending call must not run")
	}
	// A wrong hash (arguments differ from what was shown) is refused.
	if code, _ := e.call("POST", fmt.Sprintf("/api/invocations/%d/decide", inv), map[string]any{"decision": "approve", "args_sha256": "deadbeef"}); code != 409 {
		t.Fatalf("hash mismatch: %d", code)
	}
	if rec.n() != 0 {
		t.Fatal("a refused approval must not run the tool")
	}
	if code, _ := e.call("POST", fmt.Sprintf("/api/invocations/%d/decide", inv), map[string]any{"decision": "approve", "args_sha256": hash}); code != 200 {
		t.Fatalf("approve: %d", code)
	}
	e.rt.Wait()
	if rec.n() != 1 || rec.calls[0] != `{"n":1,"path":"/tmp/a"}` {
		t.Fatalf("calls: %v", rec.calls)
	}
	var actor, src string
	e.rt.DB.QueryRow(context.Background(), `SELECT actor, decision_source FROM tool_invocations WHERE id=$1`, inv).Scan(&actor, &src)
	if actor != "owner" || src != "owner" {
		t.Fatalf("actor=%s source=%s", actor, src)
	}
	if code, _ := e.call("POST", fmt.Sprintf("/api/invocations/%d/decide", inv), map[string]any{"decision": "deny", "args_sha256": hash}); code != 409 {
		t.Fatalf("second decision: %d", code)
	}
	// Output reaches the model inside nonce-tagged untrusted-data markers.
	if m := lastToolMessage(e, 1); !strings.Contains(m, "<tool-output-") || !strings.Contains(m, "untrusted") {
		t.Fatalf("tool output not framed: %s", m)
	}
}

func TestDeniedCallReturnsToAgent(t *testing.T) {
	e := setup(t)
	e.configure("")
	rec := e.withTool(policy.Ask)
	e.setAgent("---\ntools: [rec]\n---\nUse tools.")
	e.script.Steps = []llm.Step{toolStep("rec", `{}`), {Text: "ok, not doing that"}}
	id := e.start("go")
	inv, hash := e.invocation(id, "pending")
	e.call("POST", fmt.Sprintf("/api/invocations/%d/decide", inv), map[string]any{"decision": "deny", "args_sha256": hash})
	e.rt.Wait()
	if rec.n() != 0 || !strings.Contains(lastToolMessage(e, 1), "denied") {
		t.Fatalf("calls=%d msg=%s", rec.n(), lastToolMessage(e, 1))
	}
	_, got := e.call("GET", "/api/tasks/"+id, nil)
	if got["task"].(map[string]any)["status"] != "completed" {
		t.Fatalf("%v", got["task"])
	}
}

func TestNoRuleUsesToolDefault(t *testing.T) {
	e := setup(t)
	e.configure("")
	rec := e.withTool(policy.Allow) // a built-in that declares allow
	e.setAgent("---\ntools: [rec]\n---\nUse tools.")
	e.script.Steps = []llm.Step{toolStep("rec", `{}`), {Text: "done"}}
	e.start("go")
	e.rt.Wait()
	if rec.n() != 1 {
		t.Fatalf("an allow-by-default built-in should run without approval; calls=%d", rec.n())
	}
}

func TestUnassignedToolIsBlockedByTheRuntime(t *testing.T) {
	e := setup(t)
	e.configure("")
	rec := e.withTool(policy.Allow)
	e.setAgent("Use no tools.") // rec exists but is not assigned
	e.script.Steps = []llm.Step{toolStep("rec", `{}`), {Text: "done"}}
	id := e.start("go")
	e.rt.Wait()
	var st, src string
	e.rt.DB.QueryRow(context.Background(), `SELECT status, decision_source FROM tool_invocations WHERE task_id=$1`, id).Scan(&st, &src)
	if rec.n() != 0 || st != "blocked" || src != "not_assigned" {
		t.Fatalf("calls=%d %s %s", rec.n(), st, src)
	}
	for _, td := range e.script.Calls[0].Tools {
		if td.Name == "rec" {
			t.Fatal("unassigned tools must not be offered")
		}
	}
}

func TestApprovalFromAnotherOriginIsRefused(t *testing.T) {
	e := setup(t)
	e.configure("")
	rec := e.withTool(policy.Ask)
	e.setAgent("---\ntools: [rec]\n---\nUse tools.")
	e.script.Steps = []llm.Step{toolStep("rec", `{}`), {Text: "done"}}
	id := e.start("go")
	inv, hash := e.invocation(id, "pending")

	svc := &auth.Service{DB: e.rt.DB, CookieName: "arb_a_session"}
	h := server.New(server.Config{UI: fstest.MapFS{}, DB: e.rt.DB, Auth: svc, Origin: "http://a.localhost:8080", API: (&api.API{RT: e.rt}).Handler()})
	tok, _ := svc.IssueToken(context.Background(), "claim")
	sid, err := svc.Claim(context.Background(), tok, "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	post := func(origin string) int {
		r := httptest.NewRequest("POST", fmt.Sprintf("/api/invocations/%d/decide", inv), strings.NewReader(fmt.Sprintf(`{"decision":"approve","args_sha256":%q}`, hash)))
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		r.AddCookie(&http.Cookie{Name: "arb_a_session", Value: sid})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if post("http://b.localhost:8081") != 403 || post("") != 403 {
		t.Fatal("approval from another app's origin must be refused")
	}
	time.Sleep(100 * time.Millisecond)
	if rec.n() != 0 {
		t.Fatal("tool ran after a refused approval")
	}
	if post("http://a.localhost:8080") != 200 {
		t.Fatal("the app's own origin must work")
	}
	e.rt.Wait()
	if rec.n() != 1 {
		t.Fatal("approved call did not run")
	}
}

// fakeMCP serves one tool named "echo". Close it to simulate an offline service.
func fakeMCP(t *testing.T) *httptest.Server {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		case "tools/list":
			result = map[string]any{"tools": []map[string]any{{"name": "echo", "description": "Echoes", "inputSchema": map[string]any{"type": "object"}}}}
		case "tools/call":
			result = map[string]any{"content": []map[string]any{{"type": "text", "text": "echoed: " + string(m.Params)}}}
		default:
			result = map[string]any{}
		}
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": *m.ID, "result": result})
		w.Header().Set("Content-Type", "application/json")
		w.Write(b)
	}))
	t.Cleanup(s.Close)
	return s
}

func TestExternalToolAddedWhileRunning(t *testing.T) {
	e := setup(t)
	e.configure("")
	mcp := fakeMCP(t)
	// The agent cannot use a tool that does not exist yet.
	e.setAgent("---\ntools: [ext__echo]\n---\nUse tools.")
	e.script.Steps = []llm.Step{toolStep("ext__echo", `{"x":1}`), {Text: "done"}}
	id := e.start("before registration")
	e.rt.Wait()
	var st string
	e.rt.DB.QueryRow(context.Background(), `SELECT status FROM tool_invocations WHERE task_id=$1`, id).Scan(&st)
	if st != "failed" || !strings.Contains(e.script.Calls[0].System, "unavailable") {
		t.Fatalf("status=%s system=%q", st, e.script.Calls[0].System)
	}

	// Register the server without restarting. New external tools default to ask.
	code, out := e.call("POST", "/api/mcp-servers", map[string]any{"name": "ext", "url": mcp.URL, "token": "tok-1"})
	if code != 201 || out["warning"] != nil {
		t.Fatalf("register: %d %v", code, out)
	}
	e.script.Steps = []llm.Step{toolStep("ext__echo", `{"x":1}`), {Text: "done"}}
	id = e.start("after registration")
	inv, hash := e.invocation(id, "pending")
	var src string
	e.rt.DB.QueryRow(context.Background(), `SELECT decision_source FROM tool_invocations WHERE id=$1`, inv).Scan(&src)
	if src != "tool_default" {
		t.Fatalf("a call matching no rule must take the tool default (ask); source=%s", src)
	}
	e.call("POST", fmt.Sprintf("/api/invocations/%d/decide", inv), map[string]any{"decision": "approve", "args_sha256": hash})
	e.rt.Wait()
	if m := lastToolMessage(e, len(e.script.Calls)-1); !strings.Contains(m, "echoed:") || !strings.Contains(m, "<tool-output-") {
		t.Fatalf("external result: %s", m)
	}

	// Another agent definition without the tool cannot call it.
	e.setAgent("Use no tools.")
	e.script.Steps = []llm.Step{toolStep("ext__echo", `{}`), {Text: "done"}}
	id = e.start("unassigned")
	e.rt.Wait()
	e.rt.DB.QueryRow(context.Background(), `SELECT decision_source FROM tool_invocations WHERE task_id=$1`, id).Scan(&src)
	if src != "not_assigned" {
		t.Fatalf("source=%s", src)
	}

	// Offline: the owner sees which tool is unavailable, and so does the agent.
	mcp.Close()
	_, srvs := e.call("POST", "/api/mcp-servers/1/refresh", nil)
	if srvs["ok"] != false {
		t.Fatalf("refresh of an offline server: %v", srvs)
	}
	resp, _ := http.Get(e.srv.URL + "/api/tools")
	var list []map[string]any
	json.NewDecoder(resp.Body).Decode(&list)
	found := false
	for _, x := range list {
		if x["identity"] == "ext__echo" {
			found = true
			if x["available"] != false || !strings.Contains(x["reason"].(string), "offline") {
				t.Fatalf("owner view: %v", x)
			}
		}
	}
	if !found {
		t.Fatal("offline tool must stay listed")
	}
	e.setAgent("---\ntools: [ext__echo]\n---\nUse tools.")
	e.script.Steps = []llm.Step{{Text: "done"}}
	e.start("offline")
	e.rt.Wait()
	last := e.script.Calls[len(e.script.Calls)-1]
	if !strings.Contains(last.System, "ext__echo") || !strings.Contains(last.System, "offline") || hasTool(last.Tools, "ext__echo") {
		t.Fatalf("agent view: %q tools=%d", last.System, len(last.Tools))
	}
	// The owner sees the server's error text. The model gets only a fixed status, never that text.
	if strings.Contains(last.System, "cannot reach") || strings.Contains(last.System, "127.0.0.1") {
		t.Fatalf("server error text reached the system prompt: %q", last.System)
	}
}

func TestMCPServerURLValidation(t *testing.T) {
	e := setup(t)
	for _, u := range []string{"ftp://x", "http://169.254.169.254/mcp", "http://u:p@x/"} {
		if code, _ := e.call("POST", "/api/mcp-servers", map[string]any{"name": "bad", "url": u}); code != 400 {
			t.Errorf("%s: %d", u, code)
		}
	}
	if code, _ := e.call("POST", "/api/mcp-servers", map[string]any{"name": "Bad Name", "url": "http://localhost:1"}); code != 400 {
		t.Error("bad name accepted")
	}
}

func hasTool(tools []llm.ToolDef, name string) bool {
	for _, t := range tools {
		if t.Name == name {
			return true
		}
	}
	return false
}
