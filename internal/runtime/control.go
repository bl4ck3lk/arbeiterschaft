package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/bl4ck3lk/arbeiterschaft/internal/defs"
	"github.com/bl4ck3lk/arbeiterschaft/internal/llm"
	"github.com/bl4ck3lk/arbeiterschaft/internal/policy"
	"github.com/bl4ck3lk/arbeiterschaft/internal/tools"
	"github.com/jackc/pgx/v5"
)

var (
	ErrNoQuestion = errors.New("no such question")
	ErrAnswered   = errors.New("this question was already answered or cancelled")
)

// askTool lets any agent ask the owner a question. Only the asking run waits;
// other runs of the task continue. The question is saved before the owner sees it.
func (rt *Runtime) askTool(taskID string, runID int64) *tools.Tool {
	return &tools.Tool{
		Identity: "ask_owner", Source: "builtin", Available: true, Default: policy.Allow, Trusted: true, NoTimeout: true, RepeatSafe: true,
		Description: "Ask the owner a question and wait for the answer. Use it when you need a decision or a fact only the owner knows.",
		Schema:      json.RawMessage(`{"type":"object","required":["question"],"properties":{"question":{"type":"string"}}}`),
		Call: func(ctx context.Context, args json.RawMessage) (string, bool, error) {
			// Exact key, like the policy engine reads it: the encoding/json struct match ignores case.
			var raw map[string]json.RawMessage
			var in struct{ Question string }
			if json.Unmarshal(args, &raw) != nil || len(raw) != 1 || json.Unmarshal(raw["question"], &in.Question) != nil || strings.TrimSpace(in.Question) == "" {
				return "ask_owner takes one argument, question, with non-empty text", true, nil
			}
			bg := context.WithoutCancel(ctx)
			tx, err := rt.DB.Begin(bg)
			if err != nil {
				return "", false, err
			}
			defer tx.Rollback(bg)
			// A restarted run repeats this call with the same invocation: it finds the saved question again.
			inv, _ := ctx.Value(invKey{}).(int64)
			// Cancel and the end of a task take this lock too. A question is only added to a task that is still open.
			var tstatus string
			if err := tx.QueryRow(bg, `SELECT status FROM tasks WHERE id=$1 FOR UPDATE`, taskID).Scan(&tstatus); err != nil {
				return "", false, err
			}
			switch tstatus {
			case "cancelled", "failed", "completed", "completed_with_errors":
				return "The task has ended, so the owner cannot be asked.", true, nil
			}
			var qid int64
			err = tx.QueryRow(bg, `SELECT id FROM questions WHERE invocation_id=$1`, inv).Scan(&qid)
			if errors.Is(err, pgx.ErrNoRows) {
				if err := tx.QueryRow(bg, `INSERT INTO questions (task_id, run_id, question, invocation_id) VALUES ($1,$2,$3,$4) RETURNING id`,
					taskID, runID, in.Question, nullInv(inv)).Scan(&qid); err != nil {
					return "", false, err
				}
				tx.Exec(bg, `UPDATE tasks SET status='needs_input', updated_at=now() WHERE id=$1 AND status='running'`, taskID)
				addEvent(bg, tx, taskID, "question.asked", map[string]any{"question": qid, "run": runID, "text": in.Question})
			} else if err != nil {
				return "", false, err
			}
			if err := tx.Commit(bg); err != nil {
				return "", false, err
			}
			rt.Hub.Saved(taskID)
			ch := rt.waiter(-qid)
			defer rt.dropWaiter(-qid)
			for {
				var status string
				var answer *string
				if err := rt.DB.QueryRow(bg, `SELECT status, answer FROM questions WHERE id=$1`, qid).Scan(&status, &answer); err != nil {
					return "", false, err
				}
				switch status {
				case "answered":
					return "The owner answered: " + *answer, false, nil
				case "cancelled":
					return "The question was cancelled.", true, nil
				}
				select {
				case <-ch:
				case <-time.After(2 * time.Second):
				case <-ctx.Done():
					return "", false, ctx.Err()
				}
			}
		},
	}
}

// Answer routes the owner's answer back to the asking run.
func (rt *Runtime) Answer(ctx context.Context, qid int64, answer string) error {
	answer = strings.TrimSpace(answer)
	if answer == "" || len(answer) > 20000 {
		return errors.New("the answer must be between 1 and 20000 characters")
	}
	tx, err := rt.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// Lock the task row first, as Cancel does, so two answers to different questions of one task
	// are applied one after the other and the last one sees that no question is left.
	var taskID, status string
	var run int64
	if err := tx.QueryRow(ctx, `SELECT task_id FROM questions WHERE id=$1`, qid).Scan(&taskID); err != nil {
		return ErrNoQuestion
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM tasks WHERE id=$1 FOR UPDATE`, taskID); err != nil {
		return err
	}
	if err := tx.QueryRow(ctx, `SELECT run_id, status FROM questions WHERE id=$1 FOR UPDATE`, qid).Scan(&run, &status); err != nil {
		return ErrNoQuestion
	}
	if status != "pending" {
		return ErrAnswered
	}
	tx.Exec(ctx, `UPDATE questions SET status='answered', answer=$1, answered_at=now() WHERE id=$2`, answer, qid)
	// The task is Needs input only while some question is pending.
	tx.Exec(ctx, `UPDATE tasks SET status='running', updated_at=now() WHERE id=$1 AND status='needs_input'
		AND NOT EXISTS (SELECT 1 FROM questions WHERE task_id=$1 AND status='pending')`, taskID)
	if err := addEvent(ctx, tx, taskID, "question.answered", map[string]any{"question": qid, "run": run}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	rt.wmu.Lock()
	ch := rt.waiters[-qid]
	rt.wmu.Unlock()
	if ch != nil { // no waiter: the asking run polls the saved answer
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	rt.Hub.Saved(taskID)
	return nil
}

// Pause stops a task from starting new model calls. A call in progress finishes first.
func (rt *Runtime) Pause(ctx context.Context, taskID string) error {
	return rt.setStatus(ctx, taskID, "paused", "task.paused", []string{"running", "needs_input"})
}

// Resume continues a paused task.
func (rt *Runtime) Resume(ctx context.Context, taskID string) error {
	tx, err := rt.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var status string
	if err := tx.QueryRow(ctx, `SELECT status FROM tasks WHERE id=$1 FOR UPDATE`, taskID).Scan(&status); err != nil {
		return ErrNoTask
	}
	if status != "paused" {
		return errors.New("the task is not paused")
	}
	tag, err := tx.Exec(ctx, `UPDATE runs SET status='queued' WHERE task_id=$1 AND status='paused'`, taskID)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE tasks SET status=CASE WHEN EXISTS (SELECT 1 FROM questions WHERE task_id=$1 AND status='pending') THEN 'needs_input' ELSE 'running' END, updated_at=now() WHERE id=$1`, taskID); err != nil {
		return err
	}
	if err := addEvent(ctx, tx, taskID, "task.resumed", map[string]any{}); err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		// The last run finished while the task was paused, so nothing will settle the task but this.
		settleTask(ctx, tx, taskID)
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	rt.Hub.Saved(taskID)
	rt.kick()
	return nil
}

func (rt *Runtime) setStatus(ctx context.Context, taskID, to, event string, from []string) error {
	tx, err := rt.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var status string
	if err := tx.QueryRow(ctx, `SELECT status FROM tasks WHERE id=$1 FOR UPDATE`, taskID).Scan(&status); err != nil {
		return ErrNoTask
	}
	ok := false
	for _, f := range from {
		ok = ok || f == status
	}
	if !ok {
		return fmt.Errorf("a task in state %s cannot do that", status)
	}
	tx.Exec(ctx, `UPDATE tasks SET status=$1, updated_at=now() WHERE id=$2`, to, taskID)
	if err := addEvent(ctx, tx, taskID, event, map[string]any{}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	rt.Hub.Saved(taskID)
	return nil
}

// Retry runs a failed task again from its saved conversation. It needs no model:
// it stays usable when the main agent's own connection has failed. The new
// attempt links to the failed one.
func (rt *Runtime) Retry(ctx context.Context, taskID string) error {
	tx, err := rt.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var status string
	if err := tx.QueryRow(ctx, `SELECT status FROM tasks WHERE id=$1 FOR UPDATE`, taskID).Scan(&status); err != nil {
		return ErrNoTask
	}
	if status != "failed" {
		return errors.New("only a failed task can be retried")
	}
	// Use edited instructions unless the edit would switch the task between chat and decision.
	var agent string
	var oldRev *int64
	var wasDecision bool
	err = tx.QueryRow(ctx, `SELECT agent, definition_revision, COALESCE((snapshot->>'is_decision')::boolean, false)
		FROM runs WHERE task_id=$1 AND kind='root' AND status='failed' ORDER BY id LIMIT 1`, taskID).Scan(&agent, &oldRev, &wasDecision)
	if errors.Is(err, pgx.ErrNoRows) {
		return errors.New("the task has no failed run to retry")
	}
	if err != nil {
		return err
	}
	var newRev int64
	keepPinned := false
	if oldRev != nil {
		current, rev, err := defs.Current(ctx, tx, "agent", agent)
		if err != nil {
			return err
		}
		newRev = rev
		keepPinned = wasDecision != (len(current.Questions) > 0)
		if keepPinned {
			newRev = *oldRev
		}
	} else {
		newRev, _, _ = defs.CurrentBody(ctx, tx, "agent", agent)
	}
	tag, err := tx.Exec(ctx, `UPDATE runs SET status='queued', error=NULL, finished_at=NULL,
		definition_revision=CASE WHEN $2 THEN definition_revision END, snapshot=CASE WHEN $2 THEN snapshot END
		WHERE task_id=$1 AND kind='root' AND status='failed'`, taskID, keepPinned)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errors.New("the task has no failed run to retry")
	}
	if _, err := tx.Exec(ctx, `UPDATE tasks SET status='running', updated_at=now() WHERE id=$1`, taskID); err != nil {
		return err
	}
	if err := addEvent(ctx, tx, taskID, "task.retried", map[string]any{"agent": agent, "from_revision": oldRev, "to_revision": newRev}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	rt.Hub.Saved(taskID)
	rt.kick()
	return nil
}

// TaskQuestions uses ad hoc questions first, then the root run's pinned agent.
// Before the first snapshot, the worker uses the current agent definition.
func TaskQuestions(ctx context.Context, q defs.Querier, taskID string) (json.RawMessage, error) {
	var questions []byte
	var agent string
	var body *string
	err := q.QueryRow(ctx, `SELECT t.questions, COALESCE(r.agent, 'main'), v.body
		FROM tasks t LEFT JOIN runs r ON r.task_id=t.id AND r.kind='root'
		LEFT JOIN definitions d ON d.kind='agent' AND d.name=r.agent AND t.questions IS NULL
		LEFT JOIN definition_revisions v ON v.definition_id=d.id AND v.id=COALESCE(r.definition_revision,d.current_revision)
		WHERE t.id=$1 ORDER BY r.id LIMIT 1`, taskID).Scan(&questions, &agent, &body)
	if err != nil || len(questions) > 0 || body == nil {
		return questions, err
	}
	d, err := defs.Parse("agent", agent, *body)
	if err != nil || len(d.Questions) == 0 {
		return nil, err
	}
	return json.Marshal(d.Questions)
}

// Nudge sends the owner's message to the task's main agent. A running agent
// reads it before its next model call. A finished task reopens.
func (rt *Runtime) Nudge(ctx context.Context, taskID, text string) error {
	text = strings.TrimSpace(text)
	if text == "" || len(text) > 20000 {
		return errors.New("the message must be between 1 and 20000 characters")
	}
	tx, err := rt.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var status string
	if err := tx.QueryRow(ctx, `SELECT status FROM tasks WHERE id=$1 FOR UPDATE`, taskID).Scan(&status); err != nil {
		return ErrNoTask
	}
	switch status {
	case "failed":
		return errors.New("the task failed; use Retry")
	case "cancelled":
		return errors.New("the task was cancelled")
	case "budget_exhausted":
		return errors.New("the task is out of budget; raise the limit first")
	}
	questions, err := TaskQuestions(ctx, tx, taskID)
	if err != nil {
		return err
	}
	if len(questions) > 0 {
		return errors.New("decision tasks are single-pass and do not take follow-up messages")
	}
	if _, err := tx.Exec(ctx, `INSERT INTO task_nudges (task_id, text) VALUES ($1,$2)`, taskID, text); err != nil {
		return err
	}
	// A root run that already answered starts again so it can act on the message.
	tag, _ := tx.Exec(ctx, `UPDATE runs SET status='queued', finished_at=NULL WHERE task_id=$1 AND kind='root' AND status='completed'`, taskID)
	reopened := tag.RowsAffected() > 0
	if reopened && status != "paused" {
		tx.Exec(ctx, `UPDATE tasks SET status='running', updated_at=now() WHERE id=$1`, taskID)
	}
	if err := addEvent(ctx, tx, taskID, "owner.message", map[string]any{"text": text}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	rt.Hub.Saved(taskID)
	if reopened {
		rt.kick()
	}
	return nil
}

// takeNudges hands pending owner messages to the root run as user messages.
func (rt *Runtime) takeNudges(ctx context.Context, taskID string, runID int64) ([]llm.Message, error) {
	tx, err := rt.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	// Only the execution that still owns the run may take owner messages. A stale worker would mark them delivered and lose them.
	if _, err := tx.Exec(ctx, `SELECT 1 FROM tasks WHERE id=$1 FOR UPDATE`, taskID); err != nil {
		return nil, err
	}
	if ok, err := holdClaim(ctx, tx, runID); err != nil {
		return nil, err
	} else if !ok {
		return nil, errLostClaim
	}
	rows, err := tx.Query(ctx, `SELECT id, text FROM task_nudges WHERE task_id=$1 AND status='pending' ORDER BY id FOR UPDATE`, taskID)
	if err != nil {
		return nil, err
	}
	var ids []int64
	var out []llm.Message
	for rows.Next() {
		var id int64
		var t string
		rows.Scan(&id, &t)
		ids = append(ids, id)
		out = append(out, llm.Message{Role: "user", Text: "Message from the owner: " + t})
	}
	rows.Close()
	for i, id := range ids {
		b, _ := json.Marshal(out[i])
		if _, err := tx.Exec(ctx, `INSERT INTO run_messages (run_id, seq, message) SELECT $1, COALESCE(max(seq)+1, 0), $2 FROM run_messages WHERE run_id=$1`, runID, b); err != nil {
			return nil, err
		}
		tx.Exec(ctx, `UPDATE task_nudges SET status='delivered' WHERE id=$1`, id)
	}
	return out, tx.Commit(ctx)
}

func nullInv(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}
