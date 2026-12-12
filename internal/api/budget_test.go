package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bl4ck3lk/arbeiterschaft/internal/llm"
	"github.com/bl4ck3lk/arbeiterschaft/internal/policy"
	"github.com/bl4ck3lk/arbeiterschaft/internal/runtime"
)

func (e *env) task(id string) map[string]any {
	_, got := e.call("GET", "/api/tasks/"+id, nil)
	return got
}

func (e *env) startWith(input string, l *runtime.Limits) string {
	body := map[string]any{"input": input}
	if l != nil {
		body["limits"] = l
	}
	code, out := e.call("POST", "/api/tasks", body)
	if code != 201 {
		e.t.Fatalf("start: %d %v", code, out)
	}
	return out["id"].(string)
}

func status(got map[string]any) string { return got["task"].(map[string]any)["status"].(string) }

// An agent that keeps calling a tool until the turn limit stops it.
func (e *env) toolLoop(n int) {
	e.withTool(policy.Allow)
	e.setAgent("---\ntools: [rec]\n---\nUse tools.")
	for i := 0; i < n; i++ {
		e.script.Steps = append(e.script.Steps, llm.Step{
			ToolCalls: []llm.ToolCall{{ID: fmt.Sprint("c", i), Name: "rec", Args: json.RawMessage(`{}`)}},
			Usage:     &llm.Usage{Input: 100, Output: 10}})
	}
}

func TestTurnLimitExhaustsBudgetRaiseResumesAndKeepsSpend(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.toolLoop(10)
	e.script.Steps = append(e.script.Steps[:0:0], e.script.Steps...)
	id := e.startWith("loop", &runtime.Limits{Tokens: 100000, Turns: 3})
	e.rt.Wait()
	got := e.task(id)
	if status(got) != "budget_exhausted" {
		t.Fatalf("status %s", status(got))
	}
	b := got["budget"].(map[string]any)
	// Two ordinary turns fit above the one-turn wrap-up reserve; the third call is the wrap-up call.
	if b["turns_used"] != float64(3) {
		t.Fatalf("budget %v", b)
	}
	last := e.script.Calls[len(e.script.Calls)-1]
	if !last.NoTools || !strings.Contains(last.System, "budget is nearly used up") {
		t.Fatalf("wrap-up call must forbid tool calls and ask for a progress note: %+v", last)
	}
	// Raising below the spend is refused. Raising above it resumes the same run, with spend kept.
	if code, _ := e.call("POST", "/api/tasks/"+id+"/raise-limit", map[string]any{"tokens": 100000, "turns": 2}); code != 409 {
		t.Fatalf("lower limit: %d", code)
	}
	spent := b["tokens_spent"]
	e.script.Steps = []llm.Step{{Text: "all done", Usage: &llm.Usage{Input: 10, Output: 5}}}
	if code, out := e.call("POST", "/api/tasks/"+id+"/raise-limit", map[string]any{"tokens": 100000, "turns": 10}); code != 200 {
		t.Fatalf("raise: %d %v", code, out)
	}
	e.rt.Wait()
	got = e.task(id)
	b2 := got["budget"].(map[string]any)
	if status(got) != "completed" || b2["tokens_spent"].(float64) <= spent.(float64) || b2["turns_used"] != float64(4) {
		t.Fatalf("after raise: %s %v", status(got), b2)
	}
}

func TestBudgetExhaustedSurvivesRestartAndCancelEndsIt(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.toolLoop(10)
	id := e.startWith("loop", &runtime.Limits{Tokens: 100000, Turns: 2})
	e.rt.Wait()
	if status(e.task(id)) != "budget_exhausted" {
		t.Fatal("not exhausted")
	}
	// A new process starts without raising the limit: the task stays exhausted and nothing runs.
	n := len(e.script.Calls)
	rt2 := runtime.New(e.rt.DB, e.rt.Keys, true)
	rt2.NewClient = e.rt.NewClient
	rt2.Start(context.Background())
	rt2.Wait()
	if status(e.task(id)) != "budget_exhausted" || len(e.script.Calls) != n {
		t.Fatalf("restart changed state: %s calls %d->%d", status(e.task(id)), n, len(e.script.Calls))
	}
	if code, _ := e.call("POST", "/api/tasks/"+id+"/cancel", nil); code != 200 {
		t.Fatalf("cancel: %d", code)
	}
	rt2.Wait()
	if status(e.task(id)) != "cancelled" {
		t.Fatal("cancel did not end the task")
	}
	if code, _ := e.call("POST", "/api/tasks/"+id+"/raise-limit", map[string]any{"tokens": 100000, "turns": 50}); code != 409 {
		t.Fatalf("raise after cancel: %d", code)
	}
}

func TestTokenReservationUsesFullAmountWhenUsageIsMissing(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.script.Steps = []llm.Step{{Text: "no usage reported"}}
	id := e.startWith("x", nil)
	e.rt.Wait()
	b := e.task(id)["budget"].(map[string]any)
	if b["estimated"] != true || b["tokens_spent"].(float64) < 4096 || b["tokens_reserved"] != float64(0) {
		t.Fatalf("%v", b)
	}
}

func TestSettingsDefaultsAndTaskOverrides(t *testing.T) {
	e := setup(t)
	e.configure("")
	if code, _ := e.call("PUT", "/api/settings/budget", map[string]any{"tokens": 50000, "turns": 7}); code != 200 {
		t.Fatal("set defaults")
	}
	if code, _ := e.call("PUT", "/api/settings/budget", map[string]any{"tokens": 10, "turns": 7}); code != 400 {
		t.Fatal("too-small limit accepted")
	}
	id := e.startWith("x", nil)
	e.rt.Wait()
	b := e.task(id)["budget"].(map[string]any)
	if b["tokens"] != float64(50000) || b["turns"] != float64(7) {
		t.Fatalf("defaults: %v", b)
	}
	// A later change to the defaults does not move a task's limits.
	e.call("PUT", "/api/settings/budget", map[string]any{"tokens": 90000, "turns": 9})
	if e.task(id)["budget"].(map[string]any)["tokens"] != float64(50000) {
		t.Fatal("task limit moved")
	}
	id = e.startWith("y", &runtime.Limits{Tokens: 30000, Turns: 4})
	e.rt.Wait()
	if e.task(id)["budget"].(map[string]any)["turns"] != float64(4) {
		t.Fatal("override ignored")
	}
	if code, _ := e.call("POST", "/api/tasks", map[string]any{"input": "z", "limits": map[string]any{"tokens": 5, "turns": 1}}); code != 409 {
		t.Fatal("invalid override accepted")
	}
}

func TestTwoTasksCompeteForSeparateBudgets(t *testing.T) {
	// Reservations are per task: one task's spend never blocks another.
	e := setup(t)
	e.configure("")
	e.toolLoop(6)
	a := e.startWith("a", &runtime.Limits{Tokens: 100000, Turns: 2})
	e.rt.Wait()
	e.script.Steps = []llm.Step{{Text: "fine", Usage: &llm.Usage{Input: 1, Output: 1}}}
	b := e.startWith("b", nil)
	e.rt.Wait()
	if status(e.task(a)) != "budget_exhausted" || status(e.task(b)) != "completed" {
		t.Fatalf("a=%s b=%s", status(e.task(a)), status(e.task(b)))
	}
}

// Crash while a model call is in flight: the new process settles the open
// reservation in full, marks the attempt Interrupted, and retries it as a
// linked attempt that draws from the same budget.
func TestCrashDuringModelCallIsReconciledAndRetried(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.rt.LeaseTTL = 300 * time.Millisecond
	e.script.Steps = []llm.Step{{Text: "never delivered", Delay: time.Hour}}
	id := e.startWith("x", nil)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var n int
		e.rt.DB.QueryRow(context.Background(), `SELECT count(*) FROM attempts a JOIN runs r ON r.id=a.run_id WHERE r.task_id=$1 AND a.status='running'`, id).Scan(&n)
		if n == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	e.rt.Kill()
	e.rt.Wait()
	var open int
	e.rt.DB.QueryRow(context.Background(), `SELECT count(*) FROM reservations WHERE task_id=$1 AND status='reserved'`, id).Scan(&open)
	if open != 1 {
		t.Fatalf("a crash must leave the reservation open, found %d", open)
	}
	// While unresolved, the reservation stays charged.
	if u := e.task(id)["budget"].(map[string]any); u["tokens_reserved"].(float64) < 4096 {
		t.Fatalf("open reservation not charged: %v", u)
	}

	e.script.Steps = []llm.Step{{Text: "recovered", Usage: &llm.Usage{Input: 3, Output: 3}}}
	rt2 := runtime.New(e.rt.DB, e.rt.Keys, true)
	rt2.NewClient = e.rt.NewClient
	rt2.LeaseTTL, rt2.PollEvery = 300*time.Millisecond, 50*time.Millisecond
	// Until the dead worker's lease expires, the new process must not take the run.
	rt2.Start(context.Background())
	time.Sleep(100 * time.Millisecond)
	if status(e.task(id)) != "running" || len(e.script.Calls) != 1 {
		t.Fatalf("run taken before its lease expired: %s calls=%d", status(e.task(id)), len(e.script.Calls))
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && status(e.task(id)) != "completed"; time.Sleep(50 * time.Millisecond) {
	}
	rt2.Wait()
	got := e.task(id)
	atts := got["attempts"].([]any)
	if status(got) != "completed" || len(atts) != 2 {
		t.Fatalf("status %s attempts %d", status(got), len(atts))
	}
	first, second := atts[0].(map[string]any), atts[1].(map[string]any)
	if first["status"] != "interrupted" || second["retry_of"] != first["id"] {
		t.Fatalf("%v %v", first, second)
	}
	b := got["budget"].(map[string]any)
	if b["tokens_spent"].(float64) < 4096+6 || b["turns_used"] != float64(2) || b["tokens_reserved"] != float64(0) || b["estimated"] != true {
		t.Fatalf("budget after recovery: %v", b)
	}
}

func TestCancelStopsRunningCall(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.script.Steps = []llm.Step{{Text: "slow", Delay: time.Hour}}
	id := e.startWith("x", nil)
	time.Sleep(200 * time.Millisecond)
	if code, _ := e.call("POST", "/api/tasks/"+id+"/cancel", nil); code != 200 {
		t.Fatal("cancel")
	}
	e.rt.Wait()
	got := e.task(id)
	a := got["attempts"].([]any)[0].(map[string]any)
	// A cancelled call is not retried.
	if status(got) != "cancelled" || len(got["attempts"].([]any)) != 1 || a["status"] != "cancelled" || got["budget"].(map[string]any)["tokens_reserved"] != float64(0) {
		t.Fatalf("%s %v %v", status(got), a, got["budget"])
	}
}
