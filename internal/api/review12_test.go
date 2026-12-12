package api_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/bl4ck3lk/arbeiterschaft/internal/llm"
	"github.com/bl4ck3lk/arbeiterschaft/internal/runtime"
)

// A run that resumes keeps the instructions it started with, not the ones the owner saved later.
func TestResumedRunKeepsItsDefinitionRevision(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.rt.LeaseTTL = 300 * time.Millisecond
	e.setAgent("---\ndescription: d\n---\nOLD instructions.")
	e.script.Steps = []llm.Step{{Text: "never", Delay: time.Hour}}
	id := e.startWith("go", nil)
	e.waitCount(`SELECT count(*) FROM attempts a JOIN runs r ON r.id=a.run_id WHERE r.task_id=$1 AND a.status='running'`, 1, id)
	e.rt.Kill()
	e.rt.Wait()
	e.setAgent("---\ndescription: d\n---\nNEW instructions.")
	e.script.Steps = []llm.Step{{Text: "done"}}
	rt2 := runtime.New(e.rt.DB, e.rt.Keys, true)
	rt2.NewClient = e.rt.NewClient
	rt2.LeaseTTL, rt2.PollEvery = 300*time.Millisecond, 50*time.Millisecond
	rt2.Start(context.Background())
	e.waitStatus(id, "completed")
	rt2.Wait()
	sys := e.script.Calls[len(e.script.Calls)-1].System
	if !strings.Contains(sys, "OLD instructions") || strings.Contains(sys, "NEW instructions") {
		t.Fatalf("system prompt: %q", sys)
	}
}

// A tool call whose arguments hold an escaped NUL is refused with an error the model can read, and the run goes on.
func TestEscapedNULInToolArgumentsIsRefused(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.withTool("allow")
	e.setAgent("---\ntools: [rec]\n---\nUse tools.")
	e.script.Steps = []llm.Step{toolStep("rec", `{"note":"a\u0000b"}`), {Text: "ok"}}
	id := e.startWith("go", nil)
	e.waitStatus(id, "completed")
	e.rt.Wait()
	var st string
	e.rt.DB.QueryRow(context.Background(), `SELECT status FROM tool_invocations WHERE task_id=$1`, id).Scan(&st)
	m := e.script.Calls[1].Messages
	if st != "blocked" || !strings.Contains(m[len(m)-1].Text, "NUL") {
		t.Fatalf("status %s, reply %q", st, m[len(m)-1].Text)
	}
}

// A browser save that names a tool nobody registered is refused with a message that names it.
func TestSaveRefusesAnUnknownToolName(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.withTool("allow")
	_, got := e.call("GET", "/api/definitions/agent/main", nil)
	rev := int64(got["revision"].(float64))
	cur := struct{ Revision int64 }{rev}
	code, body := e.call("PUT", "/api/definitions/agent/main", map[string]any{"body": "---\ntools: [recc]\n---\nx", "base_revision": cur.Revision})
	if b, _ := json.Marshal(body); code != 422 || !strings.Contains(string(b), "recc") {
		t.Fatalf("%d %v", code, body)
	}
	code, body = e.call("PUT", "/api/definitions/agent/main", map[string]any{"body": "---\ntools: [rec]\n---\nx", "base_revision": cur.Revision})
	if code != 200 {
		t.Fatalf("a registered tool: %d %v", code, body)
	}
}

// A restart while a delegate runs does not fail the delegation: the caller repeats the call,
// finds the child run again and the child finishes from its saved state.
func TestRestartDuringDelegationContinuesTheChild(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.rt.LeaseTTL = 300 * time.Millisecond
	e.agent("alpha", "alpha")
	e.setAgent("---\ndelegates: [alpha]\n---\nmain")
	e.script.Steps = []llm.Step{del("alpha", "work"), {Text: "slow child", Delay: time.Hour}}
	id := e.startWith("go", nil)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && len(e.runs(id)) < 2 {
		time.Sleep(20 * time.Millisecond)
	}
	for e.script.CallCount() < 2 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	e.rt.Kill()
	e.rt.Wait()
	e.script.Steps = []llm.Step{{Text: "child done"}, {Text: "main done"}}
	rt2 := runtime.New(e.rt.DB, e.rt.Keys, true)
	rt2.NewClient = e.rt.NewClient
	rt2.LeaseTTL, rt2.PollEvery = 300*time.Millisecond, 50*time.Millisecond
	rt2.Start(context.Background())
	e.waitStatus(id, "completed")
	rt2.Wait()
	rs := e.runs(id)
	if len(rs) != 2 || rs[1].Status != "completed" {
		t.Fatalf("runs: %+v", rs)
	}
}

// A retry runs the agent as saved now, and the timeline event names both revisions.
func TestRetryUsesTheEditedAgentAndSaysSo(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.setAgent("---\ndescription: d\n---\nOLD instructions.")
	e.script.Steps = []llm.Step{{Err: &llm.Error{Kind: "auth", Msg: "bad key"}}, {Text: "ok"}}
	id := e.startWith("go", nil)
	e.rt.Wait()
	e.setAgent("---\ndescription: d\n---\nNEW instructions.")
	if code, _ := e.call("POST", "/api/tasks/"+id+"/retry", nil); code != 200 {
		t.Fatal("retry")
	}
	e.rt.Wait()
	sys := e.script.Calls[len(e.script.Calls)-1].System
	if !strings.Contains(sys, "NEW instructions") {
		t.Fatalf("system prompt: %q", sys)
	}
	var from, to int64
	var p string
	e.rt.DB.QueryRow(context.Background(), `SELECT payload::text FROM task_events WHERE task_id=$1 AND type='task.retried'`, id).Scan(&p)
	var m map[string]any
	json.Unmarshal([]byte(p), &m)
	from, to = int64(m["from_revision"].(float64)), int64(m["to_revision"].(float64))
	if to <= from {
		t.Fatalf("event %s", p)
	}
}

// A run that resumes keeps its saved instructions but follows the current permissions.
func TestResumedRunFollowsCurrentPermissions(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.withTool("allow")
	e.rt.LeaseTTL = 300 * time.Millisecond
	e.setAgent("---\ntools: [rec]\n---\nOLD instructions.")
	e.script.Steps = []llm.Step{{Text: "never", Delay: time.Hour}}
	id := e.startWith("go", nil)
	e.waitCount(`SELECT count(*) FROM attempts a JOIN runs r ON r.id=a.run_id WHERE r.task_id=$1 AND a.status='running'`, 1, id)
	e.rt.Kill()
	e.rt.Wait()
	e.setAgent("---\ndescription: d\n---\nNEW instructions.")
	e.script.Steps = []llm.Step{{Text: "done"}}
	rt2 := runtime.New(e.rt.DB, e.rt.Keys, true)
	rt2.NewClient = e.rt.NewClient
	rt2.LeaseTTL, rt2.PollEvery = 300*time.Millisecond, 50*time.Millisecond
	rt2.Start(context.Background())
	e.waitStatus(id, "completed")
	rt2.Wait()
	last := e.script.Calls[len(e.script.Calls)-1]
	for _, tl := range last.Tools {
		if tl.Name == "rec" {
			t.Fatalf("the removed tool is still offered: %v", last.Tools)
		}
	}
	if !strings.Contains(last.System, "OLD instructions") {
		t.Fatalf("system %q", last.System)
	}
}
