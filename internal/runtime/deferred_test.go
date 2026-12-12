package runtime

import (
	"context"
	"testing"

	"github.com/bl4ck3lk/arbeiterschaft/internal/llm"
	"github.com/bl4ck3lk/arbeiterschaft/internal/testdb"
)

// seedRun makes a task with one root run claimed by owner "o".
func seedRun(t *testing.T, taskStatus, runStatus string) (*Runtime, string, int64) {
	t.Helper()
	pool := testdb.Pool(t)
	ctx := context.Background()
	var run int64
	if _, err := pool.Exec(ctx, `INSERT INTO tasks (id, title, input, status) VALUES ('t1','t','i',$1)`, taskStatus); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO runs (task_id, agent, status, claimed_by) VALUES ('t1','main',$1,'o') RETURNING id`, runStatus).Scan(&run); err != nil {
		t.Fatal(err)
	}
	return New(pool, nil, true), "t1", run
}

// A pause that lands before the wrap-up call ends must not hide the exhausted budget.
func TestExhaustAppliesWhilePaused(t *testing.T) {
	rt, task, run := seedRun(t, "paused", "running")
	rt.exhaust(withOwner(context.Background(), "o"), task, run, true)
	var ts string
	rt.DB.QueryRow(context.Background(), `SELECT status FROM tasks WHERE id=$1`, task).Scan(&ts)
	if ts != "budget_exhausted" {
		t.Fatalf("task is %s", ts)
	}
}

// A stale worker takes no owner messages.
func TestStaleWorkerTakesNoNudges(t *testing.T) {
	rt, task, run := seedRun(t, "running", "running")
	ctx := context.Background()
	rt.DB.Exec(ctx, `INSERT INTO task_nudges (task_id, text) VALUES ($1,'hello')`, task)
	if _, err := rt.takeNudges(withOwner(ctx, "stale"), task, run); err != errLostClaim {
		t.Fatalf("err = %v", err)
	}
	var st string
	rt.DB.QueryRow(ctx, `SELECT status FROM task_nudges WHERE task_id=$1`, task).Scan(&st)
	if st != "pending" {
		t.Fatalf("nudge is %s", st)
	}
	if m, err := rt.takeNudges(withOwner(ctx, "o"), task, run); err != nil || len(m) != 1 {
		t.Fatalf("owner: %v %v", m, err)
	}
}

// A call that finishes after the owner cancelled is charged and its attempt is closed.
func TestCancelledCallIsSettled(t *testing.T) {
	rt, task, run := seedRun(t, "cancelled", "cancelled")
	ctx := context.Background()
	var att, res int64
	rt.DB.QueryRow(ctx, `INSERT INTO attempts (run_id, profile, model) VALUES ($1,'p','m') RETURNING id`, run).Scan(&att)
	rt.DB.QueryRow(ctx, `INSERT INTO reservations (task_id, run_id, attempt_id, tokens) VALUES ($1,$2,$3,100) RETURNING id`, task, run, att).Scan(&res)
	rt.closeCancelledCall(ctx, run, res, att, &llm.Usage{Input: 7, Output: 3})
	var rs, as string
	var spent int64
	rt.DB.QueryRow(ctx, `SELECT r.status, r.spent_tokens, a.status FROM reservations r JOIN attempts a ON a.id=r.attempt_id WHERE r.id=$1`, res).Scan(&rs, &spent, &as)
	if rs != "settled" || spent != 10 || as != "succeeded" {
		t.Fatalf("reservation %s spent %d attempt %s", rs, spent, as)
	}
}

// Finalizing a call twice writes one result event.
func TestFinishInvocationIsIdempotent(t *testing.T) {
	rt, task, run := seedRun(t, "running", "running")
	ctx := context.Background()
	var inv int64
	if err := rt.DB.QueryRow(ctx, `INSERT INTO tool_invocations (task_id, run_id, call_id, tool, args, args_sha256, decision, decision_source, status)
		VALUES ($1,$2,'c','x','{}','h','ask','owner','denied') RETURNING id`, task, run).Scan(&inv); err != nil {
		t.Fatal(err)
	}
	rt.finishInvocation(ctx, task, inv, "x", "denied", "no", "")
	rt.finishInvocation(ctx, task, inv, "x", "denied", "no", "")
	var n int
	rt.DB.QueryRow(ctx, `SELECT count(*) FROM task_events WHERE task_id=$1 AND type='tool.result'`, task).Scan(&n)
	if n != 1 {
		t.Fatalf("%d result events", n)
	}
}
