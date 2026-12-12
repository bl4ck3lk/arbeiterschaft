package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/bl4ck3lk/arbeiterschaft/internal/defs"
	"github.com/bl4ck3lk/arbeiterschaft/internal/llm"
	"github.com/bl4ck3lk/arbeiterschaft/internal/policy"
	"github.com/bl4ck3lk/arbeiterschaft/internal/tools"
	"github.com/jackc/pgx/v5"
)

// delegateTool lets an agent hand a job to one of its allowed delegates and
// wait for the result. The delegate sees only the input the caller gives.
func (rt *Runtime) delegateTool(taskID string, parentRun int64, depth int, allowed []string) *tools.Tool {
	enum := make([]any, len(allowed))
	for i, a := range allowed {
		enum[i] = a
	}
	schema, _ := json.Marshal(map[string]any{"type": "object", "required": []string{"agent", "input"},
		"properties": map[string]any{"agent": map[string]any{"type": "string", "enum": enum}, "input": map[string]any{"type": "string"}}})
	return &tools.Tool{
		// RepeatSafe: after a restart the call is made again with the same invocation, and it continues the run it started.
		Identity: "delegate", Source: "builtin", Available: true, Default: policy.Allow, NoTimeout: true, RepeatSafe: true, Schema: schema,
		Description: "Hand a job to another agent and wait for its result. The other agent sees only the input you give. Allowed agents: " + strings.Join(allowed, ", "),
		Call: func(ctx context.Context, args json.RawMessage) (string, bool, error) {
			// Read the exact keys that approval rules read. encoding/json would also accept "Agent".
			var raw map[string]any
			if json.Unmarshal(args, &raw) != nil {
				return "delegate needs an agent and a non-empty input", true, nil
			}
			for k := range raw {
				if k != "agent" && k != "input" {
					return fmt.Sprintf("delegate does not take an argument named %q", k), true, nil
				}
			}
			var in struct{ Agent, Input string }
			in.Agent, _ = raw["agent"].(string)
			in.Input, _ = raw["input"].(string)
			if strings.TrimSpace(in.Input) == "" {
				return "delegate needs an agent and a non-empty input", true, nil
			}
			ok := false
			for _, a := range allowed {
				ok = ok || a == in.Agent
			}
			if !ok {
				return fmt.Sprintf("agent %q is not an allowed delegate", in.Agent), true, nil
			}
			if depth+1 > rt.MaxDepth {
				return fmt.Sprintf("delegation depth limit reached (%d)", rt.MaxDepth), true, nil
			}
			var child int64
			inv, _ := ctx.Value(invKey{}).(int64)
			ttl := fmt.Sprintf("%d milliseconds", rt.LeaseTTL.Milliseconds())
			// A restarted caller repeats this call with the same invocation: continue the run it started.
			adopted := false
			if inv > 0 {
				if err := rt.DB.QueryRow(ctx, `SELECT id FROM runs WHERE invocation_id=$1`, inv).Scan(&child); err == nil {
					tag, err := rt.DB.Exec(ctx, `UPDATE runs SET status='running', claimed_by=$2, lease_until=now() + $3::interval
						WHERE id=$1 AND status IN ('running','queued')`, child, ownerOr(ctx, rt.id), ttl)
					if err != nil {
						return "", false, err
					}
					adopted = tag.RowsAffected() == 1
				} else if !errors.Is(err, pgx.ErrNoRows) {
					return "", false, err
				}
			}
			if child == 0 {
				tx, err := rt.DB.Begin(ctx)
				if err != nil {
					return "", false, err
				}
				defer tx.Rollback(ctx)
				if err := tx.QueryRow(ctx, `INSERT INTO runs (task_id, agent, kind, parent_run_id, depth, input, status, claimed_by, lease_until, invocation_id)
					VALUES ($1,$2,'delegate',$3,$4,$5,'running',$6, now() + $7::interval, $8) RETURNING id`,
					taskID, in.Agent, parentRun, depth+1, in.Input, ownerOr(ctx, rt.id), ttl, nullInv(inv)).Scan(&child); err != nil {
					return "", false, err
				}
				addEvent(ctx, tx, taskID, "run.delegated", map[string]any{"from_run": parentRun, "run": child, "agent": in.Agent, "depth": depth + 1})
				if err := tx.Commit(ctx); err != nil {
					return "", false, err
				}
				adopted = true
				rt.Hub.Saved(taskID)
			}
			if adopted {
				rt.loop(ctx, taskID, child)
			}
			var status string
			var result, errText *string
			if err := rt.DB.QueryRow(context.WithoutCancel(ctx), `SELECT status, result, error FROM runs WHERE id=$1`, child).Scan(&status, &result, &errText); err != nil {
				return "", false, err
			}
			switch {
			case status == "completed" && result != nil:
				return *result, false, nil
			case ctx.Err() != nil:
				return "", false, ctx.Err()
			case errText != nil:
				return "delegation failed: " + *errText, true, nil
			}
			return "delegation ended with status " + status, true, nil
		},
	}
}

// insertTriggers writes one pending delivery per configured trigger, inside the
// transaction that saves the event.
func insertTriggers(ctx context.Context, tx pgx.Tx, taskID string, eventID int64, def defs.Def, runID int64) error {
	for i, t := range def.Triggers {
		if t.On != "run.completed" {
			continue
		}
		if _, err := tx.Exec(ctx, `INSERT INTO trigger_deliveries (task_id, event_id, trigger_id, source_run_id, target_agent)
			VALUES ($1,$2,$3,$4,$5) ON CONFLICT (event_id, trigger_id) DO NOTHING`, taskID, eventID, t.ID(def.Name, i), runID, t.Agent); err != nil {
			return err
		}
	}
	return nil
}

// dispatchTrigger delivers one pending trigger row. It reserves a slot under
// the task's cap and enqueues the follow-up in one transaction, so a crash
// cannot leave a slot used without a run, or a run without a slot. It
// returns false when nothing was delivered.
func (rt *Runtime) dispatchTrigger(ctx context.Context) bool {
	tx, err := rt.DB.Begin(ctx)
	if err != nil {
		return false
	}
	defer tx.Rollback(ctx)
	var id, eventID, sourceRun int64
	var taskID, triggerID, target string
	// Lock order is task first, then delivery: Cancel locks the task first too, so the two cannot deadlock.
	if err := tx.QueryRow(ctx, `SELECT id, task_id, event_id, trigger_id, source_run_id, target_agent FROM trigger_deliveries
		WHERE status='pending' ORDER BY id LIMIT 1`).Scan(&id, &taskID, &eventID, &triggerID, &sourceRun, &target); err != nil {
		return false
	}
	var status string
	if err := tx.QueryRow(ctx, `SELECT status FROM tasks WHERE id=$1 FOR UPDATE`, taskID).Scan(&status); err != nil {
		return false
	}
	// Another worker may have taken this delivery while this one waited for the task lock.
	if err := tx.QueryRow(ctx, `SELECT id FROM trigger_deliveries WHERE id=$1 AND status='pending' FOR UPDATE SKIP LOCKED`, id).Scan(&id); err != nil {
		return false
	}
	skip := func(cause string) bool {
		tx.Exec(ctx, `UPDATE trigger_deliveries SET status='skipped', skipped_cause=$1 WHERE id=$2`, cause, id)
		addEvent(ctx, tx, taskID, "followup.skipped", map[string]any{"trigger": triggerID, "agent": target, "cause": cause, "event": eventID})
		settleTask(ctx, tx, taskID)
		if tx.Commit(ctx) != nil {
			return false
		}
		rt.Hub.Saved(taskID)
		return true
	}
	if status == "cancelled" || status == "failed" {
		return skip("the task ended")
	}
	if _, _, err := defs.Current(ctx, tx, "agent", target); err != nil {
		return skip("the target agent does not exist")
	}
	var used, cap int
	err = tx.QueryRow(ctx, `UPDATE tasks SET triggered_runs = triggered_runs + 1 WHERE id=$1 AND triggered_runs < trigger_cap
		RETURNING triggered_runs, trigger_cap`, taskID).Scan(&used, &cap)
	if errors.Is(err, pgx.ErrNoRows) {
		return skip("the triggered-run cap for this task was reached")
	}
	if err != nil {
		return false
	}
	if rt.afterSlot != nil {
		if rt.afterSlot() != nil {
			return false // the transaction rolls back: the slot is not used and the row stays pending
		}
	}
	var result string
	tx.QueryRow(ctx, `SELECT COALESCE(result,'') FROM runs WHERE id=$1`, sourceRun).Scan(&result)
	result = clipText(result, 8000)
	// The saved result may carry text from outside the app, so it is framed as untrusted data.
	input := fmt.Sprintf("You are a follow-up to run %d (saved result, event %d).\n\n%s", sourceRun, eventID,
		tools.FrameData(fmt.Sprintf("Saved result of run %d", sourceRun), result))
	var runID int64
	if err := tx.QueryRow(ctx, `INSERT INTO runs (task_id, agent, kind, parent_run_id, input, trigger_event, trigger_id)
		VALUES ($1,$2,'followup',$3,$4,$5,$6) RETURNING id`, taskID, target, sourceRun, input, eventID, triggerID).Scan(&runID); err != nil {
		// A delivery that can never start must not stay pending: it would be retried for ever and the task would never settle.
		tx.Rollback(ctx)
		return rt.skipDelivery(ctx, id, taskID, triggerID, target, eventID, "the follow-up could not be started")
	}
	tx.Exec(ctx, `UPDATE trigger_deliveries SET status='delivered', run_id=$1 WHERE id=$2`, runID, id)
	addEvent(ctx, tx, taskID, "followup.started", map[string]any{"trigger": triggerID, "from_run": sourceRun, "run": runID, "agent": target, "event": eventID, "slot": used, "cap": cap})
	if tx.Commit(ctx) != nil {
		return false
	}
	rt.Hub.Saved(taskID)
	return true
}

// reapDelegates fails delegate runs whose worker has stopped. A delegate runs
// inside its caller's worker, so it cannot continue alone after a restart.
func (rt *Runtime) reapDelegates(ctx context.Context) {
	// A delegate that a tool call started (invocation_id) is not reaped: the caller repeats the call and the run continues.
	rows, err := rt.DB.Query(ctx, `UPDATE runs SET status='failed', error='the app stopped during the delegation', finished_at=now()
		WHERE kind='delegate' AND invocation_id IS NULL AND status IN ('running','queued') AND lease_until < now()
		RETURNING id, task_id`)
	if err != nil {
		return
	}
	type ref struct {
		run  int64
		task string
	}
	var reaped []ref
	for rows.Next() {
		var r ref
		rows.Scan(&r.run, &r.task)
		reaped = append(reaped, r)
	}
	rows.Close()
	for _, r := range reaped {
		rt.reconcile(ctx, r.task, r.run)
		rt.cancelRunQuestions(ctx, r.task, r.run) // nobody is left to read an answer
	}
}

// settleTask moves a running task to its end state once its root run has
// completed and no follow-up is active. The original answer is already visible
// while follow-ups run. A failed follow-up yields completed_with_errors.
func settleTask(ctx context.Context, tx pgx.Tx, taskID string) {
	var status string
	if tx.QueryRow(ctx, `SELECT status FROM tasks WHERE id=$1 FOR UPDATE`, taskID).Scan(&status) != nil || status != "running" {
		return
	}
	var rootDone bool
	var active, failed int
	tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM runs WHERE task_id=$1 AND kind='root' AND status='completed')`, taskID).Scan(&rootDone)
	if !rootDone {
		return
	}
	tx.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM runs WHERE task_id=$1 AND kind='followup' AND status IN ('queued','running','deferred'))
		+ (SELECT count(*) FROM trigger_deliveries WHERE task_id=$1 AND status='pending'),
		(SELECT count(*) FROM runs WHERE task_id=$1 AND kind='followup' AND status='failed')`, taskID).Scan(&active, &failed)
	if active > 0 {
		return
	}
	end := "completed"
	if failed > 0 {
		end = "completed_with_errors"
	}
	tx.Exec(ctx, `UPDATE tasks SET status=$1, updated_at=now() WHERE id=$2`, end, taskID)
	addEvent(ctx, tx, taskID, "task.completed", map[string]any{"status": end})
}

// InjectSlotFault sets a test hook that runs after a trigger slot is reserved
// and before the follow-up is enqueued. An error aborts that delivery, like a crash.
func (rt *Runtime) InjectSlotFault(f func() error) { rt.afterSlot = f }

// skipDelivery marks one delivery skipped in its own transaction, locking the task first.
func (rt *Runtime) skipDelivery(ctx context.Context, id int64, taskID, triggerID, target string, eventID int64, cause string) bool {
	tx, err := rt.DB.Begin(ctx)
	if err != nil {
		return false
	}
	defer tx.Rollback(ctx)
	var status string
	if tx.QueryRow(ctx, `SELECT status FROM tasks WHERE id=$1 FOR UPDATE`, taskID).Scan(&status) != nil {
		return false
	}
	if _, err := tx.Exec(ctx, `UPDATE trigger_deliveries SET status='skipped', skipped_cause=$1 WHERE id=$2 AND status='pending'`, cause, id); err != nil {
		return false
	}
	addEvent(ctx, tx, taskID, "followup.skipped", map[string]any{"trigger": triggerID, "agent": target, "cause": cause, "event": eventID})
	settleTask(ctx, tx, taskID)
	if tx.Commit(ctx) != nil {
		return false
	}
	rt.Hub.Saved(taskID)
	return true
}

// InjectToolFault sets a test hook that runs after a tool result is saved and before the agent is told.
func (rt *Runtime) InjectToolFault(f func()) { rt.afterToolFinish = f }

// RecoverForTest runs the recovery path for one call of the main agent. Tests use it.
func (rt *Runtime) RecoverForTest(ctx context.Context, taskID string, runID int64, tc llm.ToolCall, tool string) string {
	def, _, _ := defs.Current(ctx, rt.DB, "agent", "main")
	assigned, _ := rt.Tools.Lookup(ctx, []string{tool})
	return rt.recoverCall(ctx, taskID, runID, def, assigned, tc)
}

// cancelRunQuestions cancels what a stopped run still asks the owner. When no question is left the
// task leaves Needs input.
func (rt *Runtime) cancelRunQuestions(ctx context.Context, taskID string, runID int64) {
	tx, err := rt.DB.Begin(ctx)
	if err != nil {
		return
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT 1 FROM tasks WHERE id=$1 FOR UPDATE`, taskID); err != nil {
		return
	}
	tag, err := tx.Exec(ctx, `UPDATE questions SET status='cancelled' WHERE run_id=$1 AND status='pending'`, runID)
	if err != nil || tag.RowsAffected() == 0 {
		return
	}
	tx.Exec(ctx, `UPDATE tasks SET status='running', updated_at=now() WHERE id=$1 AND status='needs_input'
		AND NOT EXISTS (SELECT 1 FROM questions WHERE task_id=$1 AND status='pending')`, taskID)
	if tx.Commit(ctx) == nil {
		rt.Hub.Saved(taskID)
	}
}

// ArgsHashForTest is the hash recovery matches on. Tests use it.
func ArgsHashForTest(raw []byte) string { return argsHash(canonArgs(raw)) }
