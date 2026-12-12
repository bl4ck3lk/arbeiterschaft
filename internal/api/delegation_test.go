package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bl4ck3lk/arbeiterschaft/internal/defs"
	"github.com/bl4ck3lk/arbeiterschaft/internal/llm"
	"github.com/bl4ck3lk/arbeiterschaft/internal/runtime"
)

func (e *env) agent(name, body string) {
	if _, err := defs.Create(context.Background(), e.rt.DB, "agent", name, body, "test"); err != nil {
		e.t.Fatal(err)
	}
}

func del(agent, input string) llm.Step {
	b, _ := json.Marshal(map[string]string{"agent": agent, "input": input})
	return llm.Step{ToolCalls: []llm.ToolCall{{ID: "d-" + agent, Name: "delegate", Args: b}}}
}

type runRow struct {
	Agent, Kind, Status string
	Depth               int
	Parent              *int64
}

func (e *env) runs(task string) []runRow {
	rows, err := e.rt.DB.Query(context.Background(), `SELECT agent, kind, status, depth, parent_run_id FROM runs WHERE task_id=$1 ORDER BY id`, task)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []runRow
	for rows.Next() {
		var r runRow
		rows.Scan(&r.Agent, &r.Kind, &r.Status, &r.Depth, &r.Parent)
		out = append(out, r)
	}
	return out
}

func (e *env) eventTypes(task string) string {
	rows, _ := e.rt.DB.Query(context.Background(), `SELECT type FROM task_events WHERE task_id=$1 ORDER BY id`, task)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		rows.Scan(&s)
		out = append(out, s)
	}
	return strings.Join(out, ",")
}

func (e *env) waitStatus(id, want string) {
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if status(e.task(id)) == want {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	e.t.Fatalf("task stayed %s, wanted %s", status(e.task(id)), want)
}

func TestThreeAgentChainUsesResultsAndSeesOnlyItsInput(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.agent("bravo", "You are bravo.")
	e.agent("alpha", "---\ndelegates: [bravo]\n---\nYou are alpha.")
	e.setAgent("---\ndelegates: [alpha]\n---\nYou are main.")
	e.script.Steps = []llm.Step{
		del("alpha", "task for alpha"),
		del("bravo", "task for bravo"),
		{Text: "bravo-result"},
		{Text: "alpha saw bravo-result"},
		{Text: "main final"},
	}
	id := e.startWith("original secret input", nil)
	e.rt.Wait()
	got := e.task(id)
	if status(got) != "completed" {
		t.Fatalf("%s", status(got))
	}
	c := e.script.Calls
	// alpha's first request has only its own input and its own instructions.
	if len(c[1].Messages) != 1 || c[1].Messages[0].Text != "task for alpha" || !strings.Contains(c[1].System, "You are alpha") || strings.Contains(c[1].System, "You are main") {
		t.Fatalf("delegate context: %+v", c[1])
	}
	// The caller uses the delegate's result, framed as untrusted tool output.
	last := c[4].Messages[len(c[4].Messages)-1].Text
	if !strings.Contains(last, "alpha saw bravo-result") || !strings.Contains(last, "<tool-output-") {
		t.Fatalf("main did not receive alpha's result: %s", last)
	}
	rs := e.runs(id)
	if len(rs) != 3 || rs[1].Agent != "alpha" || rs[1].Depth != 1 || rs[2].Agent != "bravo" || rs[2].Depth != 2 || rs[2].Parent == nil || rs[2].Kind != "delegate" {
		t.Fatalf("runs: %+v", rs)
	}
	// Each attempt records the agent that made it.
	agents := map[string]bool{}
	for _, a := range got["attempts"].([]any) {
		agents[a.(map[string]any)["agent"].(string)] = true
	}
	if !agents["main"] || !agents["alpha"] || !agents["bravo"] {
		t.Fatalf("attempt agents: %v", agents)
	}
	// All work drew from the one task budget: five calls, five turns.
	if got["budget"].(map[string]any)["turns_used"] != float64(5) {
		t.Fatalf("budget: %v", got["budget"])
	}
}

func TestDelegateFailureReturnsToCallerAndStaysInTimeline(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.agent("alpha", "You are alpha.")
	e.setAgent("---\ndelegates: [alpha]\n---\nYou are main.")
	e.script.Steps = []llm.Step{del("alpha", "x"), {Err: &llm.Error{Kind: "auth", Msg: "bad key"}}, {Text: "I handled the failure"}}
	id := e.startWith("go", nil)
	e.rt.Wait()
	if status(e.task(id)) != "completed" {
		t.Fatalf("a recovered child error must not fail the task: %s", status(e.task(id)))
	}
	if !strings.Contains(e.eventTypes(id), "run.failed") {
		t.Fatalf("child error missing from timeline: %s", e.eventTypes(id))
	}
	if m := e.script.Calls[2].Messages; !strings.Contains(m[len(m)-1].Text, "delegation failed") {
		t.Fatalf("caller was not told: %s", m[len(m)-1].Text)
	}
}

func TestDelegationDepthAndAllowListAreEnforced(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.rt.MaxDepth = 1
	e.agent("bravo", "bravo")
	e.agent("alpha", "---\ndelegates: [bravo]\n---\nalpha")
	e.setAgent("---\ndelegates: [alpha]\n---\nmain")
	e.script.Steps = []llm.Step{
		del("alpha", "a"),
		del("bravo", "too deep"), // alpha is at depth 1, so bravo would be depth 2
		{Text: "alpha done"},
		del("zzz", "not allowed"), // main may not call an agent outside its list
		{Text: "main done"},
	}
	id := e.startWith("go", nil)
	e.rt.Wait()
	if len(e.runs(id)) != 2 {
		t.Fatalf("runs: %+v", e.runs(id))
	}
	if m := e.script.Calls[2].Messages; !strings.Contains(m[len(m)-1].Text, "depth limit") {
		t.Fatalf("alpha was not told: %s", m[len(m)-1].Text)
	}
	if m := e.script.Calls[4].Messages; !strings.Contains(m[len(m)-1].Text, "not an allowed delegate") {
		t.Fatalf("main was not told: %s", m[len(m)-1].Text)
	}
}

func TestStructuredResultIsValidatedBeforeSuccess(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.agent("scorer", "---\nresult_schema:\n  type: object\n  required: [score]\n  properties:\n    score: {type: integer}\n---\nReturn JSON.")
	e.setAgent("---\ndelegates: [scorer]\n---\nmain")
	e.script.Steps = []llm.Step{
		del("scorer", "rate"), {Text: `{"score": "high"}`}, // wrong type: the delegation fails
		del("scorer", "rate again"), {Text: `{"score": 7}`}, // valid
		{Text: "done"},
	}
	id := e.startWith("go", nil)
	e.rt.Wait()
	rs := e.runs(id)
	if len(rs) != 3 || rs[1].Status != "failed" || rs[2].Status != "completed" {
		t.Fatalf("runs: %+v", rs)
	}
	if m := e.script.Calls[2].Messages; !strings.Contains(m[len(m)-1].Text, "result_schema") {
		t.Fatalf("caller was not told why: %s", m[len(m)-1].Text)
	}
}

func TestTriggeredFollowUpRunsIndependentlyAndTaskWaitsForIt(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.agent("reviewer", "You review.")
	e.setAgent("---\ntriggers:\n  - {on: run.completed, agent: reviewer}\n---\nmain")
	e.script.Steps = []llm.Step{{Text: "the draft"}, {Text: "review notes", Delay: 400 * time.Millisecond}}
	id := e.startWith("go", nil)
	// The original answer is saved and visible while the follow-up still runs.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && !strings.Contains(e.eventTypes(id), "followup.started") {
		time.Sleep(20 * time.Millisecond)
	}
	if status(e.task(id)) != "running" || !strings.Contains(e.eventTypes(id), "message") {
		t.Fatalf("task should stay running with the answer saved: %s / %s", status(e.task(id)), e.eventTypes(id))
	}
	e.waitStatus(id, "completed")
	e.rt.Wait()
	rs := e.runs(id)
	if len(rs) != 2 || rs[1].Kind != "followup" || rs[1].Parent == nil {
		t.Fatalf("runs: %+v", rs)
	}
	in := e.script.Calls[1].Messages[0].Text
	if !strings.Contains(in, "the draft") || !strings.Contains(in, "event ") {
		t.Fatalf("follow-up lacks a reference to the saved result: %s", in)
	}
	var origin string
	e.rt.DB.QueryRow(context.Background(), `SELECT trigger_id FROM runs WHERE id=(SELECT max(id) FROM runs WHERE task_id=$1)`, id).Scan(&origin)
	if !strings.Contains(origin, "main#0:run.completed>reviewer") {
		t.Fatalf("origin not recorded: %q", origin)
	}
}

func TestFailedFollowUpYieldsCompletedWithErrors(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.agent("reviewer", "You review.")
	e.setAgent("---\ntriggers:\n  - {on: run.completed, agent: reviewer}\n---\nmain")
	e.script.Steps = []llm.Step{{Text: "the draft"}, {Err: &llm.Error{Kind: "auth", Msg: "nope"}}}
	id := e.startWith("go", nil)
	e.waitStatus(id, "completed_with_errors")
	e.rt.Wait()
}

func TestTriggerCycleStopsAtTheCapAndRecordsTheSkip(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.rt.TriggerCap = 3
	e.agent("ping", "---\ntriggers:\n  - {on: run.completed, agent: main}\n---\nping")
	e.setAgent("---\ntriggers:\n  - {on: run.completed, agent: ping}\n---\nmain")
	for i := 0; i < 10; i++ { // every step emits a fresh event, which fires the next trigger
		e.script.Steps = append(e.script.Steps, llm.Step{Text: fmt.Sprint("round ", i)})
	}
	id := e.startWith("go", nil)
	e.waitStatus(id, "completed")
	e.rt.Wait()
	rs := e.runs(id)
	followups := 0
	for _, r := range rs {
		if r.Kind == "followup" {
			followups++
		}
	}
	var cause string
	e.rt.DB.QueryRow(context.Background(), `SELECT skipped_cause FROM trigger_deliveries WHERE task_id=$1 AND status='skipped'`, id).Scan(&cause)
	if followups != 3 || !strings.Contains(cause, "cap") || !strings.Contains(e.eventTypes(id), "followup.skipped") {
		t.Fatalf("followups=%d cause=%q events=%s", followups, cause, e.eventTypes(id))
	}
}

// Crash after the slot is reserved and before the follow-up is enqueued: the
// slot is not consumed, the committed trigger row stays pending, and a later
// delivery creates exactly one run.
func TestCrashBetweenSlotAndEnqueueLosesNothingAndDuplicatesNothing(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.agent("reviewer", "You review.")
	e.setAgent("---\ntriggers:\n  - {on: run.completed, agent: reviewer}\n---\nmain")
	e.rt.InjectSlotFault(func() error { return errors.New("crash") })
	e.script.Steps = []llm.Step{{Text: "the draft"}, {Text: "review"}}
	id := e.startWith("go", nil)
	e.rt.Wait()
	var pending, used int
	e.rt.DB.QueryRow(context.Background(), `SELECT count(*) FROM trigger_deliveries WHERE task_id=$1 AND status='pending'`, id).Scan(&pending)
	e.rt.DB.QueryRow(context.Background(), `SELECT triggered_runs FROM tasks WHERE id=$1`, id).Scan(&used)
	if pending != 1 || used != 0 || len(e.runs(id)) != 1 || status(e.task(id)) != "running" {
		t.Fatalf("pending=%d used=%d runs=%d status=%s", pending, used, len(e.runs(id)), status(e.task(id)))
	}
	// A new process delivers it. Two runtimes racing deliver it once.
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		rt := runtime.New(e.rt.DB, e.rt.Keys, true)
		rt.NewClient = e.rt.NewClient
		wg.Add(1)
		go func() { defer wg.Done(); rt.Start(context.Background()); rt.Wait() }()
	}
	wg.Wait()
	e.waitStatus(id, "completed")
	n := 0
	for _, r := range e.runs(id) {
		if r.Kind == "followup" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("follow-up runs: %d", n)
	}
	// The same trigger for the same event cannot be written twice.
	var ev int64
	e.rt.DB.QueryRow(context.Background(), `SELECT event_id FROM trigger_deliveries WHERE task_id=$1`, id).Scan(&ev)
	if _, err := e.rt.DB.Exec(context.Background(), `INSERT INTO trigger_deliveries (task_id, event_id, trigger_id, source_run_id, target_agent)
		SELECT task_id, event_id, trigger_id, source_run_id, target_agent FROM trigger_deliveries WHERE task_id=$1`, id); err == nil {
		t.Fatal("a duplicate delivery row must violate the unique key")
	}
}

// Two follow-ups compete for the last capacity. Reservation happens under a
// row lock, so the limit holds however they interleave.
func TestTwoFollowUpsCompeteForTheLastTurn(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.agent("r1", "r1")
	e.agent("r2", "r2")
	e.setAgent("---\ntriggers:\n  - {on: run.completed, agent: r1}\n  - {on: run.completed, agent: r2}\n---\nmain")
	for i := 0; i < 6; i++ {
		e.script.Steps = append(e.script.Steps, llm.Step{Text: fmt.Sprint("ok ", i), Usage: &llm.Usage{Input: 1, Output: 1}})
	}
	// 3 turns: main uses 1, one turn is held for wrap-up, so only one ordinary call remains.
	id := e.startWith("go", &runtime.Limits{Tokens: 100000, Turns: 3})
	e.waitStatus(id, "budget_exhausted")
	e.rt.Wait()
	b := e.task(id)["budget"].(map[string]any)
	if b["turns_used"].(float64) > 3 {
		t.Fatalf("turn limit exceeded: %v", b)
	}
	// Raising the limit resumes the deferred follow-up.
	if code, out := e.call("POST", "/api/tasks/"+id+"/raise-limit", map[string]any{"tokens": 100000, "turns": 12}); code != 200 {
		t.Fatalf("raise: %d %v", code, out)
	}
	e.waitStatus(id, "completed")
	e.rt.Wait()
}

func TestCancelStopsTheWholeDelegationChain(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.agent("alpha", "alpha")
	e.setAgent("---\ndelegates: [alpha]\n---\nmain")
	e.script.Steps = []llm.Step{del("alpha", "slow"), {Text: "slow child", Delay: time.Hour}}
	id := e.startWith("go", nil)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && len(e.runs(id)) < 2 {
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	if code, _ := e.call("POST", "/api/tasks/"+id+"/cancel", nil); code != 200 {
		t.Fatal("cancel")
	}
	e.rt.Wait()
	for _, r := range e.runs(id) {
		if r.Status != "cancelled" {
			t.Fatalf("run not cancelled: %+v", e.runs(id))
		}
	}
	if status(e.task(id)) != "cancelled" || e.task(id)["budget"].(map[string]any)["tokens_reserved"] != float64(0) {
		t.Fatalf("%s %v", status(e.task(id)), e.task(id)["budget"])
	}
}
