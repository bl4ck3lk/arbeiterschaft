package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bl4ck3lk/arbeiterschaft/internal/llm"
	"github.com/bl4ck3lk/arbeiterschaft/internal/policy"
	"github.com/bl4ck3lk/arbeiterschaft/internal/runtime"
	"github.com/bl4ck3lk/arbeiterschaft/internal/tools"
)

// effectTool records effects. With dedupe it enforces the original idempotency key.
type effectTool struct {
	mu      sync.Mutex
	calls   int
	keys    map[string]bool
	effects int
	crash   func()
}

func (e *env) effectTool(def policy.Decision, repeatSafe bool, crash func()) *effectTool {
	et := &effectTool{keys: map[string]bool{}, crash: crash}
	e.rt.Tools.Register(&tools.Tool{Identity: "eff", Description: "has an effect", Default: def, RepeatSafe: repeatSafe,
		Schema: json.RawMessage(`{"type":"object"}`),
		Call: func(ctx context.Context, args json.RawMessage) (string, bool, error) {
			et.mu.Lock()
			et.calls++
			key := tools.IdempotencyKey(ctx)
			if !(repeatSafe && et.keys[key]) {
				et.effects++
			}
			et.keys[key] = true
			et.mu.Unlock()
			if et.crash != nil {
				et.crash()
			}
			return "effect done", false, nil
		}})
	e.setAgent("---\ntools: [eff]\n---\nUse tools.")
	return et
}

func (e *env) restart() *runtime.Runtime {
	rt := runtime.New(e.rt.DB, e.rt.Keys, true)
	rt.NewClient = e.rt.NewClient
	rt.LeaseTTL, rt.PollEvery = 300*time.Millisecond, 50*time.Millisecond
	return rt
}

func callEff() llm.Step {
	return llm.Step{ToolCalls: []llm.ToolCall{{ID: "e1", Name: "eff", Args: json.RawMessage(`{}`)}}}
}

func TestCrashAfterToolActsRepeatsOnlyWithTheOriginalIdempotencyKey(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.rt.LeaseTTL = 300 * time.Millisecond
	et := e.effectTool(policy.Allow, true, nil)
	et.crash = func() { e.rt.Kill() }
	e.script.Steps = []llm.Step{callEff(), {Text: "finished"}}
	id := e.startWith("go", nil)
	e.rt.Wait()
	rt2 := e.restart()
	rt2.Tools = e.rt.Tools // built-in tools are compiled in; the registry is the same code
	et.crash = nil
	rt2.Start(context.Background())
	e.waitStatus(id, "completed")
	rt2.Wait()
	if et.effects != 1 || et.calls != 2 {
		t.Fatalf("effects=%d calls=%d: a repeat with the same key must have one effect", et.effects, et.calls)
	}
	if !strings.Contains(e.eventTypes(id), "tool.repeated") {
		t.Fatal("the repeat must be recorded")
	}
}

func TestCrashAfterToolActsWithoutRepeatSafetyRecordsOutcomeUnknown(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.rt.LeaseTTL = 300 * time.Millisecond
	et := e.effectTool(policy.Allow, false, nil)
	et.crash = func() { e.rt.Kill() }
	e.script.Steps = []llm.Step{callEff(), {Text: "I will check first"}}
	id := e.startWith("go", nil)
	e.rt.Wait()
	rt2 := e.restart()
	rt2.Tools = e.rt.Tools
	et.crash = nil
	rt2.Start(context.Background())
	e.waitStatus(id, "completed")
	rt2.Wait()
	var st string
	e.rt.DB.QueryRow(context.Background(), `SELECT status FROM tool_invocations WHERE task_id=$1`, id).Scan(&st)
	m := e.script.Calls[1].Messages
	if et.calls != 1 || et.effects != 1 || st != "outcome_unknown" || !strings.Contains(m[len(m)-1].Text, "outcome unknown") {
		t.Fatalf("calls=%d effects=%d status=%s msg=%q", et.calls, et.effects, st, m[len(m)-1].Text)
	}
	if !strings.Contains(e.eventTypes(id), "tool.outcome_unknown") {
		t.Fatal("not recorded for review")
	}
}

func TestSavedToolResultIsNotRunAgainWhenOnlyTheMessageWasLost(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.rt.LeaseTTL = 300 * time.Millisecond
	et := e.effectTool(policy.Allow, false, nil)
	e.rt.InjectToolFault(func() { e.rt.Kill() })
	e.script.Steps = []llm.Step{callEff(), {Text: "ok"}}
	id := e.startWith("go", nil)
	e.rt.Wait()
	rt2 := e.restart()
	rt2.Tools = e.rt.Tools
	rt2.Start(context.Background())
	e.waitStatus(id, "completed")
	rt2.Wait()
	m := e.script.Calls[1].Messages
	if et.calls != 1 || !strings.Contains(m[len(m)-1].Text, "effect done") {
		t.Fatalf("calls=%d msg=%q", et.calls, m[len(m)-1].Text)
	}
}

func TestPendingApprovalSurvivesRestartAndStaysActionable(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.rt.LeaseTTL = 300 * time.Millisecond
	et := e.effectTool(policy.Ask, false, nil)
	e.script.Steps = []llm.Step{callEff(), {Text: "done"}}
	id := e.startWith("go", nil)
	inv, hash := e.invocation(id, "pending")
	e.rt.Kill()
	e.rt.Wait()
	rt2 := e.restart()
	rt2.Tools = e.rt.Tools
	rt2.Start(context.Background())
	time.Sleep(900 * time.Millisecond)
	var st string
	e.rt.DB.QueryRow(context.Background(), `SELECT status FROM tool_invocations WHERE id=$1`, inv).Scan(&st)
	if st != "pending" || et.calls != 0 {
		t.Fatalf("approval must stay pending: %s calls=%d", st, et.calls)
	}
	// Still exactly one pending invocation: the restart did not ask again.
	var n int
	e.rt.DB.QueryRow(context.Background(), `SELECT count(*) FROM tool_invocations WHERE task_id=$1`, id).Scan(&n)
	if n != 1 {
		t.Fatalf("invocations: %d", n)
	}
	if code, _ := e.call("POST", fmt.Sprintf("/api/invocations/%d/decide", inv), map[string]any{"decision": "approve", "args_sha256": hash}); code != 200 {
		t.Fatal("approve")
	}
	e.waitStatus(id, "completed")
	rt2.Wait()
	if et.calls != 1 {
		t.Fatalf("calls=%d", et.calls)
	}
}

func TestPendingQuestionSurvivesRestartAndRoutesTheAnswer(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.rt.LeaseTTL = 300 * time.Millisecond
	e.script.Steps = []llm.Step{ask("Which one?"), {Text: "thanks"}}
	id := e.startWith("go", nil)
	q := e.pendingQuestion(id)
	e.rt.Kill()
	e.rt.Wait()
	rt2 := e.restart()
	rt2.Start(context.Background())
	time.Sleep(900 * time.Millisecond)
	var n int
	e.rt.DB.QueryRow(context.Background(), `SELECT count(*) FROM questions WHERE task_id=$1`, id).Scan(&n)
	if n != 1 || status(e.task(id)) != "needs_input" {
		t.Fatalf("questions=%d status=%s", n, status(e.task(id)))
	}
	if code, _ := e.call("POST", fmt.Sprintf("/api/questions/%d/answer", q), map[string]any{"answer": "the second"}); code != 200 {
		t.Fatal("answer")
	}
	e.waitStatus(id, "completed")
	rt2.Wait()
	m := e.script.Calls[1].Messages
	if m[len(m)-1].Text != "The owner answered: the second" {
		t.Fatalf("%q", m[len(m)-1].Text)
	}
}

func TestPauseAlsoHoldsADelegate(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.withTool(policy.Allow)
	e.agent("alpha", "---\ntools: [rec]\n---\nalpha")
	e.setAgent("---\ndelegates: [alpha]\n---\nmain")
	e.script.Steps = []llm.Step{
		del("alpha", "work"),
		{ToolCalls: []llm.ToolCall{{ID: "r", Name: "rec", Args: json.RawMessage(`{}`)}}, Delay: 300 * time.Millisecond},
		{Text: "alpha done"},
		{Text: "main done"},
	}
	id := e.startWith("go", nil)
	e.waitAttempts(id, 2) // the main agent's call, then the delegate's first call
	e.call("POST", "/api/tasks/"+id+"/pause", nil)
	time.Sleep(900 * time.Millisecond)
	if e.script.CallCount() != 2 || status(e.task(id)) != "paused" {
		t.Fatalf("a paused task must not start the delegate's next call: calls=%d status=%s", e.script.CallCount(), status(e.task(id)))
	}
	e.call("POST", "/api/tasks/"+id+"/resume", nil)
	e.waitStatus(id, "completed")
	e.rt.Wait()
}

// A provider may reuse a call ID. Recovery must match the stored invocation by tool and
// arguments too, or it could dispatch one call under another call's approval.
func TestRecoveryDoesNotMatchAnInvocationOfAnotherToolOrArguments(t *testing.T) {
	e := setup(t)
	e.configure("")
	et := e.effectTool(policy.Allow, true, nil)
	e.script.Steps = []llm.Step{{Text: "unused"}}
	id := e.startWith("go", nil)
	e.rt.Wait()
	var run, att int64
	e.rt.DB.QueryRow(context.Background(), `SELECT r.id, a.id FROM runs r JOIN attempts a ON a.run_id=r.id WHERE r.task_id=$1`, id).Scan(&run, &att)
	// An earlier, finished invocation under call ID "dup" for another tool and other arguments.
	e.rt.DB.Exec(context.Background(), `INSERT INTO tool_invocations (task_id, run_id, attempt_id, call_id, tool, args, args_sha256, decision, decision_source, status, result)
		VALUES ($1,$2,$3,'dup','other_tool','{"x":1}','abc','allow','tool_default','succeeded','old result')`, id, run, att)
	out := e.rt.RecoverForTest(context.Background(), id, run, llm.ToolCall{ID: "dup", Name: "eff", Args: json.RawMessage(`{"y":2}`)}, "eff")
	if et.calls != 1 || strings.Contains(out, "old result") {
		t.Fatalf("calls=%d out=%q: the call must be evaluated afresh", et.calls, out)
	}
}

// A call from an earlier turn can have the same id, tool and arguments. Recovery must not return its result.
func TestRecoveryDoesNotMatchAnInvocationOfAnEarlierTurn(t *testing.T) {
	e := setup(t)
	e.configure("")
	et := e.effectTool(policy.Allow, true, nil)
	e.script.Steps = []llm.Step{{Text: "unused"}}
	id := e.startWith("go", nil)
	e.rt.Wait()
	ctx := context.Background()
	var run, old int64
	e.rt.DB.QueryRow(ctx, `SELECT r.id, a.id FROM runs r JOIN attempts a ON a.run_id=r.id WHERE r.task_id=$1`, id).Scan(&run, &old)
	args := json.RawMessage(`{"y":2}`)
	e.rt.DB.Exec(ctx, `INSERT INTO tool_invocations (task_id, run_id, attempt_id, call_id, tool, args, args_sha256, decision, decision_source, status, result)
		VALUES ($1,$2,$3,'dup','eff',$4,$5,'allow','tool_default','succeeded','old result')`, id, run, old, args, runtime.ArgsHashForTest(args))
	// The newest turn is a later attempt of the same run.
	e.rt.DB.Exec(ctx, `INSERT INTO attempts (run_id, profile, model, status) VALUES ($1,'p','m','succeeded')`, run)
	out := e.rt.RecoverForTest(ctx, id, run, llm.ToolCall{ID: "dup", Name: "eff", Args: args}, "eff")
	if et.calls != 1 || strings.Contains(out, "old result") {
		t.Fatalf("calls=%d out=%q: a call of an earlier turn must not answer this one", et.calls, out)
	}
}

// waitAttempts waits until the task has started n model calls.
func (e *env) waitAttempts(task string, n int) {
	e.t.Helper()
	for i := 0; i < 200; i++ {
		var got int
		e.rt.DB.QueryRow(context.Background(), `SELECT count(*) FROM attempts a JOIN runs r ON r.id=a.run_id WHERE r.task_id=$1`, task).Scan(&got)
		if got >= n {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	e.t.Fatalf("the task never started %d model calls", n)
}
