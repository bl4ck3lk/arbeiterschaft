package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/bl4ck3lk/arbeiterschaft/internal/defs"
	"github.com/bl4ck3lk/arbeiterschaft/internal/llm"
	"github.com/bl4ck3lk/arbeiterschaft/internal/policy"
	"github.com/bl4ck3lk/arbeiterschaft/internal/tools"
	"github.com/jackc/pgx/v5"
)

const (
	defaultToolTimeout = 60 * time.Second
	maxToolOutput      = 32 << 10
)

var (
	ErrNoInvocation = errors.New("no such tool call")
	ErrDecided      = errors.New("this tool call was already decided")
	ErrArgsChanged  = errors.New("the arguments differ from what you were shown")
)

func argsHash(args json.RawMessage) string {
	h := sha256.Sum256(args)
	return hex.EncodeToString(h[:])
}

func (rt *Runtime) waiter(id int64) chan struct{} {
	rt.wmu.Lock()
	defer rt.wmu.Unlock()
	ch := rt.waiters[id]
	if ch == nil {
		ch = make(chan struct{}, 1)
		rt.waiters[id] = ch
	}
	return ch
}

func (rt *Runtime) dropWaiter(id int64) {
	rt.wmu.Lock()
	delete(rt.waiters, id)
	rt.wmu.Unlock()
}

// callTool applies the runtime's own checks before any dispatch: the tool must
// be assigned to the agent, the policy must allow it, and an "ask" decision
// waits for the owner. The model's text is never trusted for any of this.
func (rt *Runtime) callTool(ctx context.Context, taskID string, runID, attemptID int64, def defs.Def,
	assigned map[string]*tools.Tool, tc llm.ToolCall) string {
	tool := assigned[tc.Name]
	args := canonArgs(tc.Args)

	var res policy.Result
	status, errText := "", ""
	var probe map[string]json.RawMessage
	json.Unmarshal(args, &probe)
	switch {
	case probe[badArgsKey] != nil:
		res = policy.Result{Decision: policy.Block, Source: "invalid_arguments"}
		status, errText = "blocked", "the arguments contain a NUL character or invalid text, so the call was not run"
	case tool == nil:
		res = policy.Result{Decision: policy.Block, Source: "not_assigned"}
		status, errText = "blocked", "this tool is not assigned to the agent"
	case !tool.Available:
		res = policy.Result{Decision: policy.Block, Source: "unavailable"}
		status, errText = "failed", "tool unavailable: "+tool.ModelNote
	default:
		res = policy.Evaluate(def.Rules, tool.Info(), args)
		// Only the tool default gives way: an owner's own ask or block rule still applies.
		if res.Decision == policy.Ask && res.Source == "tool_default" && tool.Identity == "web_fetch" && tool.Source == "builtin" {
			if src := rt.fetchProvenance(ctx, taskID, args); src != "" {
				res = policy.Result{Decision: policy.Allow, Source: src}
			}
		}
		switch res.Decision {
		case policy.Block:
			status, errText = "blocked", "blocked by policy"
		case policy.Ask:
			status = "pending"
		default:
			status = "approved"
		}
	}
	var ruleJSON []byte
	if res.Rule != nil {
		ruleJSON, _ = json.Marshal(res.Rule)
	}
	hash := argsHash(args)

	tx, err := rt.DB.Begin(ctx)
	if err != nil {
		return "error: " + err.Error()
	}
	defer tx.Rollback(ctx)
	var id int64
	var errP *string
	if errText != "" && status != "pending" {
		errP = &errText
	}
	var decidedAt any
	if status != "pending" {
		decidedAt = time.Now()
	}
	if err := tx.QueryRow(ctx, `INSERT INTO tool_invocations (task_id, run_id, attempt_id, call_id, tool, args, args_sha256,
		decision, decision_source, rule, status, error, decided_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13) RETURNING id`,
		taskID, runID, attemptID, tc.ID, tc.Name, args, hash, string(res.Decision), res.Source, ruleJSON, status, errP, decidedAt).Scan(&id); err != nil {
		return "error: " + err.Error()
	}
	addEvent(ctx, tx, taskID, "tool.requested", map[string]any{"invocation": id, "tool": tc.Name, "args": json.RawMessage(args),
		"args_sha256": hash, "decision": res.Decision, "source": res.Source, "status": status})
	if status == "pending" {
		addEvent(ctx, tx, taskID, "approval.requested", map[string]any{"invocation": id, "tool": tc.Name})
	}
	if err := tx.Commit(ctx); err != nil {
		return "error: " + err.Error()
	}
	rt.Hub.Saved(taskID)

	if status == "blocked" || status == "failed" {
		rt.finishInvocation(ctx, taskID, id, tc.Name, status, errText, errText)
		return "error: " + errText
	}
	return rt.proceed(ctx, taskID, runID, id, status, tool, tc.Name, args)
}

type invKey struct{}

// proceed carries a saved invocation forward: it waits while the owner has
// not decided, then dispatches the stored arguments. A restarted run enters
// here for an invocation that was already saved.
func (rt *Runtime) proceed(ctx context.Context, taskID string, runID, id int64, status string, tool *tools.Tool, name string, args json.RawMessage) string {
	if status == "pending" {
		ch := rt.waiter(id)
		defer rt.dropWaiter(id)
		for status == "pending" {
			if err := rt.DB.QueryRow(ctx, `SELECT status FROM tool_invocations WHERE id=$1`, id).Scan(&status); err != nil {
				return "error: " + err.Error()
			}
			if status != "pending" {
				break
			}
			select {
			case <-ch:
			case <-time.After(2 * time.Second):
			case <-ctx.Done():
				return "error: cancelled"
			}
		}
		if status == "denied" {
			rt.finishInvocation(ctx, taskID, id, name, "denied", "", "")
			return "error: the owner denied this tool call"
		}
	}

	// Dispatch from the stored arguments only.
	// Only the execution that still holds the run may start the tool.
	tag, err := rt.DB.Exec(ctx, `UPDATE tool_invocations SET status='running' WHERE id=$1 AND status='approved'
		AND ($3 = '' OR EXISTS (SELECT 1 FROM runs WHERE id=$2 AND claimed_by=$3 AND status='running'))`, id, runID, ownerOf(ctx))
	if err != nil {
		return "error: " + err.Error()
	}
	if tag.RowsAffected() == 0 {
		return "error: this run was stopped before the tool started"
	}
	// A delegation runs a whole agent. It is bounded by the task budget, cancel and the lease, not by this timeout.
	cctx, cancel := ctx, context.CancelFunc(func() {})
	if !tool.NoTimeout {
		cctx, cancel = context.WithTimeout(ctx, rt.ToolTimeout)
	}
	defer cancel()
	cctx = context.WithValue(tools.WithIdempotencyKey(cctx, fmt.Sprintf("inv-%d", id)), invKey{}, id)
	cctx = tools.WithInvocation(cctx, id)
	text, isErr, err := tool.Call(cctx, args)
	if errors.Is(context.Cause(ctx), errKilled) {
		// This worker was stopped or lost its claim. The outcome is not saved, so recovery sees a running call.
		return "error: cancelled"
	}
	if err != nil {
		text, isErr = err.Error(), true // an owner cancel also lands here: the call ended, so it gets a final status
	}
	text = clipText(text, maxToolOutput) // valid UTF-8 without NUL: PostgreSQL rejects anything else
	final, errMsg := "succeeded", ""
	if isErr {
		final, errMsg = "failed", text
	}
	rt.finishInvocation(ctx, taskID, id, name, final, errMsg, text)
	if rt.afterToolFinish != nil {
		rt.afterToolFinish()
	}
	return toolMessage(tool, name, final, text)
}

func toolMessage(tool *tools.Tool, name, status, text string) string {
	switch {
	case status == "succeeded" && tool != nil && tool.Trusted:
		return text
	case status == "failed":
		return tools.Frame(name, "error: "+text)
	}
	return tools.Frame(name, text)
}

// recoverCall settles a tool call that a restarted run finds open. It never
// dispatches a call twice by accident: only a call that had not started, or
// whose tool enforces the original idempotency key, goes out again.
func (rt *Runtime) recoverCall(ctx context.Context, taskID string, runID int64, def defs.Def, assigned map[string]*tools.Tool, tc llm.ToolCall) string {
	// The assistant message was saved by the latest succeeded attempt. A call from an earlier turn
	// can have the same id, tool and arguments, so only invocations of that attempt count.
	var aid int64
	rt.DB.QueryRow(ctx, `SELECT id FROM attempts WHERE run_id=$1 AND status='succeeded' ORDER BY id DESC LIMIT 1`, runID).Scan(&aid)
	var id int64
	var status, errText, result, argsText string
	err := rt.DB.QueryRow(ctx, `SELECT id, status, COALESCE(error,''), COALESCE(result,''), args::text FROM tool_invocations
		WHERE run_id=$1 AND attempt_id=$5 AND call_id=$2 AND tool=$3 AND args_sha256=$4 ORDER BY id DESC LIMIT 1`,
		runID, tc.ID, tc.Name, argsHash(canonArgs(tc.Args)), aid).Scan(&id, &status, &errText, &result, &argsText)
	if errors.Is(err, pgx.ErrNoRows) {
		// The assistant message was saved but the invocation never was, so nothing ran. Start it normally.
		return rt.callTool(ctx, taskID, runID, aid, def, assigned, tc)
	}
	if err != nil {
		return "error: " + err.Error()
	}
	tool := assigned[tc.Name]
	args := json.RawMessage(argsText)
	switch status {
	case "pending", "approved":
		if tool == nil || !tool.Available {
			rt.finishInvocation(ctx, taskID, id, tc.Name, "failed", "tool unavailable after restart", "")
			return "error: tool unavailable after restart"
		}
		return rt.proceed(ctx, taskID, runID, id, status, tool, tc.Name, args)
	case "running":
		if tool != nil && tool.Available && tool.RepeatSafe {
			// The tool enforces the original idempotency key, so a repeat has one effect.
			rt.DB.Exec(ctx, `UPDATE tool_invocations SET status='approved' WHERE id=$1 AND status='running'`, id)
			rt.event(ctx, taskID, "tool.repeated", map[string]any{"invocation": id, "tool": tc.Name, "key": fmt.Sprintf("inv-%d", id)})
			return rt.proceed(ctx, taskID, runID, id, "approved", tool, tc.Name, args)
		}
		const msg = "outcome unknown: the app stopped while this tool call was running, so it may or may not have taken effect. It was not repeated. Check the result before calling it again."
		rt.DB.Exec(ctx, `UPDATE tool_invocations SET status='outcome_unknown', error=$2, finished_at=now() WHERE id=$1 AND status='running'`, id, msg)
		rt.event(ctx, taskID, "tool.outcome_unknown", map[string]any{"invocation": id, "tool": tc.Name})
		return "error: " + msg
	case "denied":
		// Same record as a live denial: finished_at and a tool.result event.
		rt.finishInvocation(ctx, taskID, id, tc.Name, "denied", "", "")
		return "error: the owner denied this tool call"
	case "blocked", "outcome_unknown":
		return "error: " + errText
	case "failed":
		if result == "" { // failed before dispatch
			return "error: " + errText
		}
		return toolMessage(tool, tc.Name, "failed", errText)
	default: // succeeded: the result was saved, only the message to the agent was lost
		return toolMessage(tool, tc.Name, "succeeded", result)
	}
}

func (rt *Runtime) event(ctx context.Context, taskID, typ string, payload any) {
	tx, err := rt.DB.Begin(ctx)
	if err != nil {
		return
	}
	defer tx.Rollback(ctx)
	addEvent(ctx, tx, taskID, typ, payload)
	if tx.Commit(ctx) == nil {
		rt.Hub.Saved(taskID)
	}
}

func (rt *Runtime) finishInvocation(ctx context.Context, taskID string, id int64, tool, status, errText, result string) {
	var e, r *string
	if errText != "" {
		e = &errText
	}
	if result != "" {
		r = &result
	}
	// The final status is saved even when the run was cancelled meanwhile: the tool did run.
	ctx = context.WithoutCancel(ctx)
	tx, err := rt.DB.Begin(ctx)
	if err != nil {
		return
	}
	defer tx.Rollback(ctx)
	// A restart can finalize the same call twice: only the first one changes the row and writes the event.
	tag, err := tx.Exec(ctx, `UPDATE tool_invocations SET status=$1, error=$2, result=$3, finished_at=now() WHERE id=$4 AND finished_at IS NULL`, status, e, r, id)
	if err != nil || tag.RowsAffected() == 0 {
		return
	}
	preview, _ := cutText(result, 2000)
	addEvent(ctx, tx, taskID, "tool.result", map[string]any{"invocation": id, "tool": tool, "status": status, "preview": preview, "error": errText})
	if tx.Commit(ctx) == nil {
		rt.Hub.Saved(taskID)
	}
}

// Decide records the owner's answer to a pending approval. The answer binds to
// the stored tool and arguments: argsHash must match what the owner was shown.
func (rt *Runtime) Decide(ctx context.Context, id int64, approve bool, hash, actor string) error {
	status := "denied"
	if approve {
		status = "approved"
	}
	tx, err := rt.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var taskID, tool string
	var cur, stored string
	err = tx.QueryRow(ctx, `SELECT task_id, tool, status, args_sha256 FROM tool_invocations WHERE id=$1 FOR UPDATE`, id).Scan(&taskID, &tool, &cur, &stored)
	switch {
	case err != nil:
		return ErrNoInvocation
	case cur != "pending":
		return ErrDecided
	case stored != hash:
		return ErrArgsChanged
	}
	if _, err := tx.Exec(ctx, `UPDATE tool_invocations SET status=$1, decision_source='owner', actor=$2, decided_at=now() WHERE id=$3`, status, actor, id); err != nil {
		return err
	}
	if err := addEvent(ctx, tx, taskID, "approval.decided", map[string]any{"invocation": id, "tool": tool, "status": status, "actor": actor}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	select {
	case rt.waiter(id) <- struct{}{}:
	default:
	}
	rt.Hub.Saved(taskID)
	return nil
}

// canonArgs is the one form in which arguments are stored, shown and hashed.
func canonArgs(raw json.RawMessage) json.RawMessage {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if len(raw) == 0 || dec.Decode(&v) != nil {
		return json.RawMessage(`{}`)
	}
	obj, ok := v.(map[string]any)
	if !ok || obj == nil {
		return json.RawMessage(`{}`)
	}
	// Marshal sorts keys at every depth. JSONB also reorders nested keys and rewrites numbers, so the
	// result must not depend on either: the same arguments must hash the same after a database round trip.
	canon, err := json.Marshal(normalize(obj))
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return canon
}

// normalize rewrites every number to one decimal form, so 1e2, 100 and 100.0 are the same value.
func normalize(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			x[k] = normalize(e)
		}
	case []any:
		for i, e := range x {
			x[i] = normalize(e)
		}
	case json.Number:
		return canonNumber(x)
	}
	return v
}

// canonNumber gives one text form to every spelling of a number, without arithmetic: 1.0, 1e0 and 1
// are the same, and so are 1e2 and 100. The PostgreSQL JSONB column rewrites numbers on its own, so the
// hash must not depend on the spelling. A literal that is too long or has an odd exponent stays as written.
func canonNumber(n json.Number) json.Number {
	lit := string(n)
	if len(lit) > 1000 {
		return n
	}
	neg := strings.HasPrefix(lit, "-")
	lit = strings.TrimPrefix(lit, "-")
	exp := 0
	if i := strings.IndexAny(lit, "eE"); i >= 0 {
		e := strings.TrimPrefix(lit[i+1:], "+")
		if len(strings.TrimLeft(e, "-")) > 6 {
			return n
		}
		v, err := strconv.Atoi(e)
		if err != nil {
			return n
		}
		exp, lit = v, lit[:i]
	}
	intPart, frac, _ := strings.Cut(lit, ".")
	digits := strings.TrimLeft(intPart+frac, "0")
	exp -= len(frac)
	if digits == "" {
		return "0"
	}
	if t := strings.TrimRight(digits, "0"); t != digits {
		exp += len(digits) - len(t)
		digits = t
	}
	out := digits
	switch {
	case exp >= 0 && exp <= 30:
		out = digits + strings.Repeat("0", exp)
	case exp < 0 && exp >= -30:
		if k := -exp; k >= len(digits) {
			out = "0." + strings.Repeat("0", k-len(digits)) + digits
		} else {
			out = digits[:len(digits)-k] + "." + digits[len(digits)-k:]
		}
	default:
		out = digits + "e" + strconv.Itoa(exp)
	}
	if neg {
		out = "-" + out
	}
	return json.Number(out)
}
