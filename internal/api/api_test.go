package api_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bl4ck3lk/arbeiterschaft/internal/api"
	"github.com/bl4ck3lk/arbeiterschaft/internal/crypto"
	"github.com/bl4ck3lk/arbeiterschaft/internal/defs"
	"github.com/bl4ck3lk/arbeiterschaft/internal/llm"
	"github.com/bl4ck3lk/arbeiterschaft/internal/runtime"
	"github.com/bl4ck3lk/arbeiterschaft/internal/testdb"
)

type env struct {
	t        *testing.T
	rt       *runtime.Runtime
	srv      *httptest.Server
	script   *llm.Scripted
	keysSeen []string
}

func setup(t *testing.T) *env {
	pool := testdb.Pool(t)
	keys, err := crypto.Generate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	pool.Exec(ctx, `INSERT INTO installation (app_id) VALUES ('t')`)
	if err := defs.ImportIfEmpty(ctx, pool, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, script: &llm.Scripted{}}
	e.rt = runtime.New(pool, keys, true)
	e.rt.NewClient = func(p runtime.Profile) (llm.Client, error) {
		e.keysSeen = append(e.keysSeen, p.Key+"|"+p.Model)
		return e.script, nil
	}
	e.srv = httptest.NewServer((&api.API{RT: e.rt}).Handler())
	t.Cleanup(e.srv.Close)
	return e
}

func (e *env) call(method, path string, body any) (int, map[string]any) {
	var rd *strings.Reader
	b, _ := json.Marshal(body)
	rd = strings.NewReader(string(b))
	req, _ := http.NewRequest(method, e.srv.URL+path, rd)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func (e *env) configure(key string) {
	code, c := e.call("POST", "/api/connections", map[string]any{"name": "fx", "api_format": "scripted", "base_url": "", "key": key})
	if code != 201 {
		e.t.Fatalf("connection: %d %v", code, c)
	}
	code, _ = e.call("POST", "/api/profiles", map[string]any{"name": "fast", "connection_id": c["id"], "model": "m-1"})
	if code != 200 {
		e.t.Fatalf("profile: %d", code)
	}
	if code, _ = e.call("PUT", "/api/settings/default-profile", map[string]any{"profile": "fast"}); code != 200 {
		e.t.Fatalf("default: %d", code)
	}
}

func TestNoModelConfiguredRefusesTask(t *testing.T) {
	e := setup(t)
	code, out := e.call("POST", "/api/tasks", map[string]any{"input": "hello"})
	if code != 409 || !strings.Contains(out["error"].(string), "Settings") {
		t.Fatalf("%d %v", code, out)
	}
}

func TestTaskRunsAndSavesAnswer(t *testing.T) {
	e := setup(t)
	e.configure("sk-secret")
	e.script.Steps = []llm.Step{{Text: "the answer is 42", Usage: &llm.Usage{Input: 7, Output: 4}}}
	code, out := e.call("POST", "/api/tasks", map[string]any{"input": "what is the answer?"})
	if code != 201 {
		t.Fatalf("%d %v", code, out)
	}
	id := out["id"].(string)
	e.rt.Wait()
	_, got := e.call("GET", "/api/tasks/"+id, nil)
	if got["task"].(map[string]any)["status"] != "completed" {
		t.Fatalf("%v", got)
	}
	att := got["attempts"].([]any)[0].(map[string]any)
	if att["model"] != "m-1" || att["profile"] != "fast" || att["input_tokens"] != float64(7) {
		t.Fatalf("attempt: %v", att)
	}
	if e.keysSeen[0] != "sk-secret|m-1" {
		t.Fatalf("provider request used %q", e.keysSeen[0])
	}
	if e.script.Calls[0].System == "" || e.script.Calls[0].Messages[0].Text != "what is the answer?" {
		t.Fatalf("request: %+v", e.script.Calls[0])
	}
}

func TestBrokenStreamSavesNoPartialMessageAndIsRetried(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.script.Steps = []llm.Step{{Text: "one two three four", CutAfter: 2}, {Text: "final answer", Usage: &llm.Usage{Input: 5, Output: 2}}}
	_, out := e.call("POST", "/api/tasks", map[string]any{"input": "x"})
	e.rt.Wait()
	var texts []string
	rows, _ := e.rt.DB.Query(context.Background(), `SELECT payload->>'text' FROM task_events WHERE task_id=$1 AND type='message'`, out["id"])
	for rows.Next() {
		var s string
		rows.Scan(&s)
		texts = append(texts, s)
	}
	rows.Close()
	_, got := e.call("GET", "/api/tasks/"+out["id"].(string), nil)
	atts := got["attempts"].([]any)
	if len(texts) != 1 || texts[0] != "final answer" || got["task"].(map[string]any)["status"] != "completed" || len(atts) != 2 {
		t.Fatalf("texts=%v task=%v attempts=%d", texts, got["task"], len(atts))
	}
	first, second := atts[0].(map[string]any), atts[1].(map[string]any)
	if first["status"] != "interrupted" || first["interrupted"] != true || first["usage_estimated"] != true || second["retry_of"] != first["id"] {
		t.Fatalf("attempts: %v %v", first, second)
	}
	// The interrupted call is charged in full and labeled estimated; the retry draws from the same budget.
	b := got["budget"].(map[string]any)
	if b["estimated"] != true || b["turns_used"] != float64(2) || b["tokens_spent"].(float64) < 4096 {
		t.Fatalf("budget: %v", b)
	}
}

func TestKeyStorage(t *testing.T) {
	e := setup(t)
	e.configure("sk-secret-value")
	resp, _ := http.Get(e.srv.URL + "/api/connections")
	var conns []map[string]any
	json.NewDecoder(resp.Body).Decode(&conns)
	if conns[0]["has_key"] != true || strings.Contains(toJSON(conns), "sk-secret") {
		t.Fatalf("list leaks or lacks key info: %v", conns)
	}
	ctx := context.Background()
	var sealed []byte
	e.rt.DB.QueryRow(ctx, `SELECT key_ciphertext FROM connections`).Scan(&sealed)
	if strings.Contains(string(sealed), "sk-secret") {
		t.Fatal("key stored in plaintext")
	}
}

func toJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

func TestTamperedCiphertextFailsAndRotationApplies(t *testing.T) {
	e := setup(t)
	e.configure("sk-one")
	ctx := context.Background()
	if p, err := e.rt.LoadProfile(ctx, "fast"); err != nil || p.Key != "sk-one" {
		t.Fatalf("%v %v", p, err)
	}
	var id int64
	e.rt.DB.QueryRow(ctx, `SELECT id FROM connections`).Scan(&id)
	e.call("PUT", "/api/connections/"+itoa(id), map[string]any{"name": "fx", "base_url": "", "key": "sk-two"})
	if p, _ := e.rt.LoadProfile(ctx, "fast"); p.Key != "sk-two" {
		t.Fatalf("rotated key not used: %q", p.Key)
	}
	e.rt.DB.Exec(ctx, `UPDATE connections SET key_ciphertext = set_byte(key_ciphertext, 20, get_byte(key_ciphertext, 20) # 1)`)
	if _, err := e.rt.LoadProfile(ctx, "fast"); err == nil {
		t.Fatal("tampered ciphertext must fail to decrypt")
	}
	code, out := e.call("POST", "/api/tasks", map[string]any{"input": "x"})
	e.rt.Wait()
	_, got := e.call("GET", "/api/tasks/"+out["id"].(string), nil)
	if code != 201 || got["task"].(map[string]any)["status"] != "failed" {
		t.Fatalf("%d %v", code, got)
	}
}

func itoa(i int64) string { b, _ := json.Marshal(i); return string(b) }

func TestProfileResolutionOrder(t *testing.T) {
	e := setup(t)
	e.configure("")
	ctx := context.Background()
	var cid int64
	e.rt.DB.QueryRow(ctx, `SELECT id FROM connections`).Scan(&cid)
	for _, n := range []string{"declared", "override"} {
		e.call("POST", "/api/profiles", map[string]any{"name": n, "connection_id": cid, "model": n})
	}
	c, err := e.rt.ChooseProfile(ctx, "main", "")
	if err != nil || c.Name != "fast" || c.Source != "app_default" {
		t.Fatalf("%+v %v", c, err)
	}
	if c, _ = e.rt.ChooseProfile(ctx, "main", "declared"); c.Source != "agent_definition" {
		t.Fatalf("%+v", c)
	}
	e.call("PUT", "/api/settings/override/main", map[string]any{"profile": "override"})
	if c, _ = e.rt.ChooseProfile(ctx, "main", "declared"); c.Name != "override" || c.Source != "owner_override" {
		t.Fatalf("%+v", c)
	}
	// Deleting the overridden profile surfaces a broken assignment; no silent fallback.
	e.rt.DB.Exec(ctx, `DELETE FROM profiles WHERE name='override'`)
	if _, err := e.rt.ChooseProfile(ctx, "main", "declared"); err == nil || !strings.Contains(err.Error(), "owner override") {
		t.Fatalf("want broken-assignment error, got %v", err)
	}
	// Clearing the override restores the declared default.
	e.call("PUT", "/api/settings/override/main", map[string]any{"profile": ""})
	if c, _ = e.rt.ChooseProfile(ctx, "main", "declared"); c.Source != "agent_definition" {
		t.Fatalf("%+v", c)
	}
}

func TestConnectionValidation(t *testing.T) {
	e := setup(t)
	for _, c := range []map[string]any{
		{"name": "a", "api_format": "openai", "base_url": "https://api.openai.com/v1"},
		{"name": "a", "api_format": "openai", "base_url": "ftp://x"},
		{"name": "a", "api_format": "gemini", "base_url": "https://x"},
		{"name": "a", "api_format": "openai", "base_url": "https://u:p@x"},
	} {
		if code, _ := e.call("POST", "/api/connections", c); code != 400 {
			t.Errorf("%v: %d", c, code)
		}
	}
	if code, _ := e.call("POST", "/api/connections", map[string]any{"name": "ok", "api_format": "anthropic", "base_url": "https://api.anthropic.com"}); code != 201 {
		t.Errorf("valid: %d", code)
	}
}

func TestChangingBaseURLNeedsKeyAgain(t *testing.T) {
	e := setup(t)
	code, c := e.call("POST", "/api/connections", map[string]any{"name": "o", "api_format": "openai", "base_url": "https://api.openai.com", "key": "sk-1"})
	if code != 201 {
		t.Fatal(code)
	}
	id := itoa(int64(c["id"].(float64)))
	if code, _ := e.call("PUT", "/api/connections/"+id, map[string]any{"name": "o", "base_url": "https://evil.example"}); code != 400 {
		t.Errorf("url change without key: %d", code)
	}
	if code, _ := e.call("PUT", "/api/connections/"+id, map[string]any{"name": "o", "base_url": "https://evil.example", "key": "sk-2"}); code != 200 {
		t.Errorf("url change with key: %d", code)
	}
	if code, _ := e.call("PUT", "/api/connections/"+id, map[string]any{"name": "renamed", "base_url": "https://evil.example"}); code != 200 {
		t.Errorf("rename without url change: %d", code)
	}
	for _, u := range []string{"http://169.254.169.254", "http://[fe80::1]:80", "http://metadata.google.internal"} {
		if code, _ := e.call("POST", "/api/connections", map[string]any{"name": "m", "api_format": "openai", "base_url": u}); code != 400 {
			t.Errorf("%s: %d", u, code)
		}
	}
}

func TestProfileTestRequiresToolCall(t *testing.T) {
	e := setup(t)
	e.configure("")
	var pid int64
	e.rt.DB.QueryRow(context.Background(), `SELECT id FROM profiles`).Scan(&pid)
	e.script.Steps = []llm.Step{{Text: "no tool here"}, {ToolCalls: []llm.ToolCall{{ID: "1", Name: "connection_test", Args: json.RawMessage(`{"ok":true}`)}}}}
	_, bad := e.call("POST", "/api/profiles/"+itoa(pid)+"/test", nil)
	_, good := e.call("POST", "/api/profiles/"+itoa(pid)+"/test", nil)
	if bad["ok"] != false || good["ok"] != true || good["model"] != "m-1" {
		t.Fatalf("%v %v", bad, good)
	}
	if len(e.script.Calls[0].Tools) != 1 {
		t.Fatal("test request must offer a tool")
	}
}

// Live text reaches the browser before the call ends, and is not saved.
func TestStreamShowsTextBeforeCallEnds(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.script.Steps = []llm.Step{{Text: "alpha beta gamma delta", Delay: 150 * time.Millisecond}}
	_, out := e.call("POST", "/api/tasks", map[string]any{"input": "go"})
	id := out["id"].(string)

	resp, err := http.Get(e.srv.URL + "/api/tasks/" + id + "/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	var sawDeltaBeforeMessage, sawMessage bool
	var event string
	deadline := time.After(10 * time.Second)
	lines := make(chan string)
	go func() {
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
loop:
	for {
		select {
		case l, ok := <-lines:
			if !ok {
				break loop
			}
			if strings.HasPrefix(l, "event: ") {
				event = l[7:]
			}
			if event == "delta" && strings.HasPrefix(l, "data:") && !sawMessage {
				sawDeltaBeforeMessage = true
			}
			if event == "saved" && strings.Contains(l, `"type":"message"`) {
				sawMessage = true
				break loop
			}
		case <-deadline:
			t.Fatal("timeout")
		}
	}
	if !sawDeltaBeforeMessage || !sawMessage {
		t.Fatalf("delta before message: %v, message: %v", sawDeltaBeforeMessage, sawMessage)
	}
	e.rt.Wait()
	var n int
	e.rt.DB.QueryRow(context.Background(), `SELECT count(*) FROM task_events WHERE task_id=$1 AND type NOT IN ('task.created','message','task.completed','run.completed')`, id).Scan(&n)
	if n != 0 {
		t.Fatal("live deltas must not be saved")
	}
}

func TestReloadGetsLiveSnapshot(t *testing.T) {
	h := runtime.NewHub()
	h.Delta("t1", 5, "hello ")
	h.Delta("t1", 5, "wor")
	_, snap, cancel := h.Subscribe("t1")
	defer cancel()
	if snap[5] != "hello wor" {
		t.Fatalf("snapshot %v", snap)
	}
	h.EndLive("t1", 5)
	if _, snap, c2 := h.Subscribe("t1"); snap[5] != "" {
		t.Fatalf("live text must clear when the call ends: %v", snap)
	} else {
		c2()
	}
}

// A running agent finishes with the definitions it started with.
func TestRunPinsDefinitionsAtStart(t *testing.T) {
	e := setup(t)
	e.configure("")
	ctx := context.Background()
	e.script.Steps = []llm.Step{{Text: "one two three four five six", Delay: 80 * time.Millisecond}, {Text: "second"}}
	_, out := e.call("POST", "/api/tasks", map[string]any{"input": "first task"})
	time.Sleep(150 * time.Millisecond) // the first call is in progress
	rev, _, _ := defs.CurrentBody(ctx, e.rt.DB, "agent", "main")
	if _, err := defs.Save(ctx, e.rt.DB, "agent", "main", "NEW INSTRUCTIONS", "owner", rev); err != nil {
		t.Fatal(err)
	}
	e.rt.Wait()
	_, out2 := e.call("POST", "/api/tasks", map[string]any{"input": "second task"})
	e.rt.Wait()
	if strings.Contains(e.script.Calls[0].System, "NEW") || !strings.Contains(e.script.Calls[1].System, "NEW INSTRUCTIONS") {
		t.Fatalf("pinning failed: %q / %q", e.script.Calls[0].System, e.script.Calls[1].System)
	}
	var snap string
	e.rt.DB.QueryRow(ctx, `SELECT snapshot::text FROM runs r JOIN tasks t ON t.id=r.task_id WHERE t.id=$1`, out["id"]).Scan(&snap)
	if !strings.Contains(snap, `"agent_revision"`) || !strings.Contains(snap, `"model": "m-1"`) {
		t.Fatalf("snapshot: %s", snap)
	}
	_ = out2
}

func TestDefinitionsAPIConflictAndValidation(t *testing.T) {
	e := setup(t)
	_, d := e.call("GET", "/api/definitions/agent/main", nil)
	base := d["revision"]
	if code, _ := e.call("PUT", "/api/definitions/agent/main", map[string]any{"body": "v2", "base_revision": base}); code != 200 {
		t.Fatalf("save: %d", code)
	}
	code, out := e.call("PUT", "/api/definitions/agent/main", map[string]any{"body": "mine", "base_revision": base})
	latest, _ := out["latest"].(map[string]any)
	if code != 409 || latest["body"] != "v2" {
		t.Fatalf("conflict: %d %v", code, out)
	}
	code, out = e.call("PUT", "/api/definitions/agent/main", map[string]any{"body": "---\ndelegates: [ghost]\n---\nx", "base_revision": latest["revision"]})
	if code != 422 || out["problems"] == nil {
		t.Fatalf("validation: %d %v", code, out)
	}
	if code, _ := e.call("POST", "/api/definitions/skill", map[string]any{"name": "cite", "body": "Cite."}); code != 201 {
		t.Fatalf("create: %d", code)
	}
	if code, _ := e.call("POST", "/api/definitions/skill", map[string]any{"name": "cite", "body": "Cite."}); code != 422 {
		t.Fatalf("duplicate create: %d", code)
	}
}

func TestSearchKeyIsSealedAndCanBeRemoved(t *testing.T) {
	e := setup(t)
	if _, s := e.call("GET", "/api/settings", nil); s["search_key_set"] != false {
		t.Fatalf("fresh install: %v", s)
	}
	if code, _ := e.call("PUT", "/api/settings/search-key", map[string]any{"key": "bk\nsecret"}); code != 400 {
		t.Fatalf("multi-line key accepted: %d", code)
	}
	if code, out := e.call("PUT", "/api/settings/search-key", map[string]any{"key": " bk-secret "}); code != 200 || out["search_key_set"] != true {
		t.Fatalf("save: %d %v", code, out)
	}
	var stored string
	e.rt.DB.QueryRow(context.Background(), `SELECT value FROM settings WHERE key='search_key'`).Scan(&stored)
	if stored == "" || strings.Contains(stored, "bk-secret") {
		t.Fatalf("stored value must be sealed: %q", stored)
	}
	if k, err := e.rt.Tools.SearchKey(context.Background()); err != nil || k != "bk-secret" {
		t.Fatalf("read back: %q %v", k, err)
	}
	if _, s := e.call("GET", "/api/settings", nil); s["search_key_set"] != true || strings.Contains(fmt.Sprint(s), "bk-secret") {
		t.Fatalf("settings: %v", s)
	}
	if code, _ := e.call("PUT", "/api/settings/search-key", map[string]any{"key": ""}); code != 200 {
		t.Fatal("remove failed")
	}
	if k, _ := e.rt.Tools.SearchKey(context.Background()); k != "" {
		t.Fatal("key still stored after removal")
	}
}
