package api_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bl4ck3lk/arbeiterschaft/internal/llm"
	"github.com/bl4ck3lk/arbeiterschaft/internal/policy"
	"github.com/bl4ck3lk/arbeiterschaft/internal/runtime"
)

// A paused task stops a delegate at its next model call too, and the caller keeps waiting.
func TestPauseStopsADelegateAtItsNextModelCall(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.withTool(policy.Allow)
	e.agent("alpha", "---\ntools: [rec]\n---\nYou are alpha.")
	e.setAgent("---\ndelegates: [alpha]\n---\nmain")
	e.script.Steps = []llm.Step{
		del("alpha", "work"),
		{ToolCalls: []llm.ToolCall{{ID: "c", Name: "rec", Args: json.RawMessage(`{}`)}}, Delay: 300 * time.Millisecond},
		{Text: "alpha done"},
		{Text: "main done"},
	}
	id := e.startWith("go", nil)
	e.waitCallStarted(id)
	time.Sleep(100 * time.Millisecond)
	if code, _ := e.call("POST", "/api/tasks/"+id+"/pause", nil); code != 200 {
		t.Fatal("pause")
	}
	time.Sleep(900 * time.Millisecond) // the delegate's call ends, then it must not start another
	if n := e.script.CallCount(); n != 2 {
		t.Fatalf("%d model calls while paused, want 2", n)
	}
	if code, _ := e.call("POST", "/api/tasks/"+id+"/resume", nil); code != 200 {
		t.Fatal("resume")
	}
	e.waitTaskStatus(id, "completed")
	e.rt.Wait()
}

// Two answers that arrive together leave the task running, not stuck in Needs input.
func TestConcurrentAnswersLeaveTheTaskRunning(t *testing.T) {
	e := setup(t)
	e.configure("")
	for i := 0; i < 5; i++ {
		e.script.Steps = []llm.Step{{Text: "x", Delay: time.Hour}}
		id := e.startWith("go", nil)
		e.waitCount(`SELECT count(*) FROM attempts a JOIN runs r ON r.id=a.run_id WHERE r.task_id=$1 AND a.status='running'`, 1, id)
		ctx := context.Background()
		var run int64
		e.rt.DB.QueryRow(ctx, `SELECT id FROM runs WHERE task_id=$1`, id).Scan(&run)
		e.rt.DB.Exec(ctx, `UPDATE tasks SET status='needs_input' WHERE id=$1`, id)
		var qs [2]int64
		for j := range qs {
			e.rt.DB.QueryRow(ctx, `INSERT INTO questions (task_id, run_id, question) VALUES ($1,$2,'q') RETURNING id`, id, run).Scan(&qs[j])
		}
		var wg sync.WaitGroup
		for _, q := range qs {
			wg.Add(1)
			go func() { defer wg.Done(); e.rt.Answer(ctx, q, "a") }()
		}
		wg.Wait()
		if s := status(e.task(id)); s != "running" {
			t.Fatalf("round %d: task is %s after both answers", i, s)
		}
		e.rt.Cancel(ctx, id)
		e.rt.Wait()
	}
}

// A question is not added to a task that already ended.
func TestAskOwnerOnAnEndedTaskCreatesNoQuestion(t *testing.T) {
	e := setup(t)
	e.configure("")
	step := ask("anyone?")
	step.Delay = 300 * time.Millisecond
	e.script.Steps = []llm.Step{step, {Text: "after"}}
	id := e.startWith("go", nil)
	e.waitCallStarted(id)
	e.rt.DB.Exec(context.Background(), `UPDATE tasks SET status='cancelled' WHERE id=$1`, id) // ended, but this run's context lives
	e.rt.Wait()
	var n int
	e.rt.DB.QueryRow(context.Background(), `SELECT count(*) FROM questions WHERE task_id=$1`, id).Scan(&n)
	if n != 0 {
		t.Fatalf("%d questions on an ended task", n)
	}
}

// After a restart, a question of a delegate that was reaped is cancelled, and the task leaves Needs input.
func TestReapingADelegateCancelsItsQuestion(t *testing.T) {
	e := setup(t)
	e.configure("")
	id := seedHistory(t, e)
	ctx := context.Background()
	var root, child int64
	e.rt.DB.QueryRow(ctx, `SELECT id FROM runs WHERE task_id=$1`, id).Scan(&root)
	if err := e.rt.DB.QueryRow(ctx, `INSERT INTO runs (task_id, agent, kind, parent_run_id, depth, input, status, claimed_by, lease_until)
		VALUES ($1,'main','delegate',$2,1,'x','running','old/1', now() - interval '1 minute') RETURNING id`, id, root).Scan(&child); err != nil {
		t.Fatal(err)
	}
	var q int64
	e.rt.DB.QueryRow(ctx, `INSERT INTO questions (task_id, run_id, question) VALUES ($1,$2,'q') RETURNING id`, id, child).Scan(&q)
	e.rt.DB.Exec(ctx, `UPDATE tasks SET status='needs_input' WHERE id=$1`, id)
	rt2 := runtime.New(e.rt.DB, e.rt.Keys, true)
	rt2.NewClient = e.rt.NewClient
	rt2.LeaseTTL = 300 * time.Millisecond
	rt2.Start(ctx)
	e.waitCount(`SELECT count(*) FROM questions WHERE id=$1 AND status='cancelled'`, 1, q)
	e.rt.Cancel(ctx, id)
	rt2.Kill()
	rt2.Wait()
}

// A Retry after the retries of interrupted calls ran out links to the last interrupted attempt.
func TestRetryAfterExhaustedInterruptedRetriesIsLinked(t *testing.T) {
	e := setup(t)
	e.configure("")
	retryable := func() llm.Step { return llm.Step{Err: &llm.Error{Retryable: true, Kind: "server", Msg: "busy"}} }
	e.script.Steps = []llm.Step{retryable(), retryable(), retryable(), retryable(), {Text: "works now"}}
	id := e.startWith("go", nil)
	e.waitTaskStatus(id, "failed")
	e.rt.Wait()
	if code, _ := e.call("POST", "/api/tasks/"+id+"/retry", nil); code != 200 {
		t.Fatal("retry")
	}
	e.waitTaskStatus(id, "completed")
	e.rt.Wait()
	var link *int64
	e.rt.DB.QueryRow(context.Background(), `SELECT a.retry_of FROM attempts a JOIN runs r ON r.id=a.run_id WHERE r.task_id=$1 ORDER BY a.id DESC LIMIT 1`, id).Scan(&link)
	if link == nil {
		t.Fatal("the attempt after Retry is not linked")
	}
}

// An owner message is added only after the open tool call was settled, never between the call and its result.
func TestNudgeIsNotConsumedBeforeTheOpenCallCheck(t *testing.T) {
	e := setup(t)
	e.configure("")
	id := seedHistory(t, e, "a") // call "b" has no reply
	ctx := context.Background()
	e.rt.DB.Exec(ctx, `INSERT INTO task_nudges (task_id, text) VALUES ($1,'hello')`, id)
	rt2 := runtime.New(e.rt.DB, e.rt.Keys, true)
	rt2.NewClient = e.rt.NewClient
	rt2.LeaseTTL = 300 * time.Millisecond
	e.script.Steps = []llm.Step{{Text: "done"}}
	rt2.Start(ctx)
	e.waitTaskStatus(id, "completed")
	rt2.Wait()
	if len(e.script.Calls) == 0 {
		t.Fatal("no provider call")
	}
	m := e.script.Calls[len(e.script.Calls)-1].Messages
	last := m[len(m)-1]
	if last.Role != "user" || !strings.Contains(last.Text, "hello") || m[len(m)-2].Role != "tool" {
		t.Fatalf("the owner message must follow the settled tool result: %+v", m)
	}
}
