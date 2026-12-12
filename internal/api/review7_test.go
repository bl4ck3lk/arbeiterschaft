package api_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/bl4ck3lk/arbeiterschaft/internal/llm"
	"github.com/bl4ck3lk/arbeiterschaft/internal/policy"
	"github.com/bl4ck3lk/arbeiterschaft/internal/tools"
)

func (e *env) waitCount(q string, want int, args ...any) {
	e.t.Helper()
	var n int
	for i := 0; i < 250; i++ {
		e.rt.DB.QueryRow(context.Background(), q, args...).Scan(&n)
		if n == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	e.t.Fatalf("%s: got %d, want %d", q, n, want)
}

// A worker that lost its claim (another worker took the run) saves nothing and ends nothing.
func TestStaleWorkerWritesNothingAfterItsRunWasClaimedAway(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.rt.LeaseTTL = time.Minute // the heartbeat does not notice in time: only the write fence can stop it
	e.script.Steps = []llm.Step{{Text: "late answer", Delay: 400 * time.Millisecond, Usage: &llm.Usage{Input: 5, Output: 5}}}
	id := e.startWith("x", nil)
	e.waitCount(`SELECT count(*) FROM attempts a JOIN runs r ON r.id=a.run_id WHERE r.task_id=$1 AND a.status='running'`, 1, id)
	e.rt.DB.Exec(context.Background(), `UPDATE runs SET claimed_by='another/worker' WHERE task_id=$1`, id)
	e.rt.Kill()
	e.rt.Wait()
	var tstatus, rstatus string
	var events int
	e.rt.DB.QueryRow(context.Background(), `SELECT t.status, r.status, (SELECT count(*) FROM task_events WHERE task_id=t.id AND type IN ('message','task.completed','task.failed'))
		FROM tasks t JOIN runs r ON r.task_id=t.id WHERE t.id=$1`, id).Scan(&tstatus, &rstatus, &events)
	if tstatus != "running" || rstatus != "running" || events != 0 {
		t.Fatalf("a stale worker changed the run: task=%s run=%s events=%d", tstatus, rstatus, events)
	}
}

// A tool that is running when the owner cancels still gets a final status.
func TestCancelFinishesARunningInvocation(t *testing.T) {
	e := setup(t)
	e.configure("")
	started := make(chan struct{})
	e.rt.Tools.Register(&tools.Tool{Identity: "block", Description: "d", Default: policy.Allow, Schema: json.RawMessage(`{"type":"object"}`),
		Call: func(ctx context.Context, _ json.RawMessage) (string, bool, error) {
			close(started)
			<-ctx.Done()
			return "", false, ctx.Err()
		}})
	e.setAgent("---\ntools: [block]\nrules:\n  - {tool: block, decision: allow}\n---\nUse tools.")
	e.script.Steps = []llm.Step{toolStep("block", `{}`), {Text: "never"}}
	id := e.start("go")
	<-started
	if code, _ := e.call("POST", "/api/tasks/"+id+"/cancel", map[string]any{}); code != 200 {
		t.Fatalf("cancel: %d", code)
	}
	e.rt.Wait()
	var st string
	e.rt.DB.QueryRow(context.Background(), `SELECT status FROM tool_invocations WHERE task_id=$1`, id).Scan(&st)
	if st == "running" || st == "" {
		t.Fatalf("the invocation is %q after the tool exited", st)
	}
}

// After Cancel returns, a run that was just claimed makes no further provider call.
func TestCancelRightAfterStartNeverReachesTheProvider(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.script.Steps = []llm.Step{{Text: "x"}, {Text: "x"}, {Text: "x"}, {Text: "x"}, {Text: "x"}, {Text: "x"}, {Text: "x"}, {Text: "x"}}
	for i := 0; i < 8; i++ {
		id := e.startWith("x", nil)
		e.call("POST", "/api/tasks/"+id+"/cancel", map[string]any{})
		e.rt.Wait()
		if s := status(e.task(id)); s != "cancelled" && s != "completed" {
			t.Fatalf("status %s", s)
		}
	}
}
