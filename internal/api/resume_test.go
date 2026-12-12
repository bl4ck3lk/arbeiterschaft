package api_test

import (
	"context"
	"testing"
	"time"

	"github.com/bl4ck3lk/arbeiterschaft/internal/llm"
	"github.com/bl4ck3lk/arbeiterschaft/internal/runtime"
)

// seedHistory kills a run during its first model call, then replaces its saved
// conversation with one assistant message that made two calls and the given replies.
func seedHistory(t *testing.T, e *env, replies ...string) string {
	e.rt.LeaseTTL = 300 * time.Millisecond // so the killed worker's claim lapses quickly
	e.script.Steps = []llm.Step{{Text: "never delivered", Delay: time.Hour}}
	id := e.startWith("x", nil)
	for i := 0; i < 250; i++ {
		var n int
		e.rt.DB.QueryRow(context.Background(), `SELECT count(*) FROM attempts a JOIN runs r ON r.id=a.run_id WHERE r.task_id=$1 AND a.status='running'`, id).Scan(&n)
		if n == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	e.rt.Kill()
	e.rt.Wait()
	ctx := context.Background()
	var run int64
	e.rt.DB.QueryRow(ctx, `SELECT id FROM runs WHERE task_id=$1`, id).Scan(&run)
	add := func(seq int, msg string) {
		if _, err := e.rt.DB.Exec(ctx, `INSERT INTO run_messages (run_id, seq, message) VALUES ($1,$2,$3::jsonb)`, run, seq, msg); err != nil {
			t.Fatal(err)
		}
	}
	add(1, `{"role":"assistant","tool_calls":[{"id":"a","name":"nothing","args":{}},{"id":"b","name":"nothing","args":{}}]}`)
	for i, id := range replies {
		add(2+i, `{"role":"tool","tool_call_id":"`+id+`","text":"ok"}`)
	}
	return id
}

// A run that stopped after answering only some of its tool calls is recovered: each open call is settled
// before the conversation goes back to the provider, so the provider never sees an unanswered call.
func TestResumeWithAnUnansweredToolCallRecoversBeforeCallingTheProvider(t *testing.T) {
	e := setup(t)
	e.configure("")
	id := seedHistory(t, e, "a")
	calls := len(e.script.Calls)
	rt2 := runtime.New(e.rt.DB, e.rt.Keys, true)
	rt2.NewClient = e.rt.NewClient
	rt2.LeaseTTL, rt2.PollEvery = 300*time.Millisecond, 50*time.Millisecond
	rt2.Start(context.Background())
	e.waitTaskStatus(id, "completed")
	rt2.Wait()
	if len(e.script.Calls) <= calls {
		t.Fatal("the run should have called the provider after recovery")
	}
	sent := e.script.Calls[calls].Messages
	answered := map[string]bool{}
	for _, m := range sent {
		if m.Role == "tool" {
			answered[m.ToolCallID] = true
		}
	}
	if !answered["a"] || !answered["b"] {
		t.Fatalf("every call must have a reply before the provider sees it: %v", answered)
	}
	var open int
	e.rt.DB.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM attempts a JOIN runs r ON r.id=a.run_id WHERE r.task_id=$1 AND a.status='running')
		+ (SELECT count(*) FROM reservations WHERE task_id=$1 AND status='reserved')`, id).Scan(&open)
	if open != 0 {
		t.Fatalf("%d open rows left behind", open)
	}
}

func (e *env) waitTaskStatus(id, want string) {
	e.t.Helper()
	for i := 0; i < 500; i++ {
		if status(e.task(id)) == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	e.t.Fatalf("task %s is %s, want %s", id, status(e.task(id)), want)
}
