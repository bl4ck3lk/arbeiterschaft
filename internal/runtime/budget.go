package runtime

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/bl4ck3lk/arbeiterschaft/internal/llm"
	"github.com/jackc/pgx/v5"
)

const (
	DefaultTokenLimit = 200000
	DefaultTurnLimit  = 20
	MinTokenLimit     = 20000
	MaxTokenLimit     = 50000000
	MinTurnLimit      = 2
	MaxTurnLimit      = 1000
	maxOutput         = 4096 // bound on output tokens per call
	maxInterrupted    = 3    // consecutive interrupted calls before a run fails
)

// Limits are a task's token and turn limits.
type Limits struct {
	Tokens int64 `json:"tokens"`
	Turns  int   `json:"turns"`
}

func (l Limits) Validate() error {
	if l.Tokens < MinTokenLimit || l.Tokens > MaxTokenLimit {
		return fmt.Errorf("token limit must be between %d and %d", MinTokenLimit, MaxTokenLimit)
	}
	if l.Turns < MinTurnLimit || l.Turns > MaxTurnLimit {
		return fmt.Errorf("turn limit must be between %d and %d", MinTurnLimit, MaxTurnLimit)
	}
	return nil
}

// wrapReserve is the part of a limit held back for the wrap-up call.
func wrapReserve(l Limits) (tokens int64, turns int) {
	t := l.Tokens / 10
	if t < 2*maxOutput {
		t = 2 * maxOutput
	}
	return t, 1
}

// DefaultLimits reads the app defaults from Settings.
func (rt *Runtime) DefaultLimits(ctx context.Context) (Limits, error) {
	l := Limits{Tokens: DefaultTokenLimit, Turns: DefaultTurnLimit}
	for key, set := range map[string]func(int64){
		"task_token_limit": func(v int64) { l.Tokens = v },
		"task_turn_limit":  func(v int64) { l.Turns = int(v) },
	} {
		var s string
		err := rt.DB.QueryRow(ctx, `SELECT value FROM settings WHERE key=$1`, key).Scan(&s)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return l, err
		}
		if v, err := strconv.ParseInt(s, 10, 64); err == nil {
			set(v)
		}
	}
	return l, nil
}

// Usage is a task's metered spend.
type Usage struct {
	Limits
	WrapTokens int64 `json:"wrap_tokens"`
	Tokens_    int64 `json:"-"`
	Spent      int64 `json:"tokens_spent"`    // settled
	Reserved   int64 `json:"tokens_reserved"` // not yet settled
	Turns_     int   `json:"turns_used"`
	Estimated  bool  `json:"estimated"` // some spend is estimated, not reported by the provider
}

// TaskUsage reads a task's usage.
func (rt *Runtime) TaskUsage(ctx context.Context, taskID string) (Usage, error) {
	var u Usage
	err := rt.DB.QueryRow(ctx, `SELECT t.token_limit, t.turn_limit, t.wrap_tokens,
		COALESCE(SUM(CASE WHEN r.status='settled' THEN r.spent_tokens END),0),
		COALESCE(SUM(CASE WHEN r.status='reserved' THEN r.tokens END),0),
		count(r.id), COALESCE(bool_or(r.estimated),false)
		FROM tasks t LEFT JOIN reservations r ON r.task_id=t.id WHERE t.id=$1 GROUP BY t.id`, taskID).
		Scan(&u.Tokens, &u.Turns, &u.WrapTokens, &u.Spent, &u.Reserved, &u.Turns_, &u.Estimated)
	return u, err
}

// requestBytes is the size of what a call sends. A token is at least one byte, so this bounds the input tokens.
func requestBytes(system string, msgs []llm.Message, tools []llm.ToolDef) int {
	n := len(system)
	for _, m := range msgs {
		n += len(m.Text) + 16
		for _, c := range m.ToolCalls {
			n += len(c.Name) + len(c.Args) + 16
		}
	}
	for _, t := range tools {
		n += len(t.Name) + len(t.Description) + len(t.Schema)
	}
	return n
}

// requestOverhead covers framing the count above leaves out: roles, delimiters, tool-use wrappers.
const requestOverhead = 512

// estimate bounds a call's cost: an upper bound for the input plus the output bound. When the
// previous call of this run reported its input tokens, the bound is that figure plus one token for
// each byte added since, which is tight and still safe. Without it the bound is one token per byte.
func estimate(prev *priorCall, system string, msgs []llm.Message, tools []llm.ToolDef) int64 {
	b := requestBytes(system, msgs, tools)
	in := int64(b)
	if prev != nil && b >= prev.bytes {
		in = prev.input + int64(b-prev.bytes)
	}
	return in + requestOverhead + maxOutput
}

// priorCall is what the last completed call of a run told us about its own size.
type priorCall struct {
	bytes int
	input int64
}

// reserve takes capacity for one call in a single transaction, serialized per
// task by a row lock. An ordinary call must fit above the wrap-up reserve.
// It returns ok=false when the call does not fit.
func (rt *Runtime) reserve(ctx context.Context, taskID string, runID int64, est int64, wrap bool) (int64, bool, error) {
	tx, err := rt.DB.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback(ctx)
	var tl, wt int64
	var nl, wn int
	if err := tx.QueryRow(ctx, `SELECT token_limit, wrap_tokens, turn_limit, wrap_turns FROM tasks WHERE id=$1 FOR UPDATE`, taskID).Scan(&tl, &wt, &nl, &wn); err != nil {
		return 0, false, err
	}
	if ok, err := holdClaim(ctx, tx, runID); err != nil {
		return 0, false, err
	} else if !ok {
		return 0, false, errLostClaim
	}
	var used int64
	var turns int
	if err := tx.QueryRow(ctx, `SELECT COALESCE(SUM(CASE WHEN status='reserved' THEN tokens ELSE spent_tokens END),0), count(*)
		FROM reservations WHERE task_id=$1`, taskID).Scan(&used, &turns); err != nil {
		return 0, false, err
	}
	availT, availN := tl-used, nl-turns
	if !wrap {
		availT, availN = availT-wt, availN-wn
	}
	if est > availT || availN < 1 {
		return 0, false, nil
	}
	var id int64
	if err := tx.QueryRow(ctx, `INSERT INTO reservations (task_id, run_id, tokens, wrap_up) VALUES ($1,$2,$3,$4) RETURNING id`, taskID, runID, est, wrap).Scan(&id); err != nil {
		return 0, false, err
	}
	return id, true, tx.Commit(ctx)
}

// settle closes a reservation. With no reported usage the full reserved amount
// is charged and labeled estimated.
func settle(ctx context.Context, tx pgx.Tx, resID int64, u *llm.Usage) error {
	_, err := tx.Exec(ctx, `UPDATE reservations SET status='settled', settled_at=now(),
		spent_tokens = CASE WHEN $2::bigint >= 0 THEN $2 ELSE tokens END, estimated = ($2::bigint < 0)
		WHERE id=$1 AND status='reserved'`, resID, usageTotal(u))
	return err
}

func usageTotal(u *llm.Usage) int64 {
	if u == nil {
		return -1
	}
	return int64(u.Input + u.Output)
}

// RaiseLimit lifts the limits of a Budget exhausted task and queues its run.
// Spend is kept. The new limits must leave room above the spend so far.
func (rt *Runtime) RaiseLimit(ctx context.Context, taskID string, l Limits) error {
	if err := l.Validate(); err != nil {
		return err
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
	if status != "budget_exhausted" {
		return errors.New("only a task in Budget exhausted can have its limit raised")
	}
	var oldT int64
	var oldN int
	var used int64
	var turns int
	tx.QueryRow(ctx, `SELECT token_limit, turn_limit FROM tasks WHERE id=$1`, taskID).Scan(&oldT, &oldN)
	tx.QueryRow(ctx, `SELECT COALESCE(SUM(CASE WHEN status='reserved' THEN tokens ELSE spent_tokens END),0), count(*) FROM reservations WHERE task_id=$1`, taskID).Scan(&used, &turns)
	wt, wn := wrapReserve(l)
	if l.Tokens < oldT || l.Turns < oldN || l.Tokens-wt-maxOutput <= used || l.Turns-wn <= turns {
		return fmt.Errorf("the new limits must exceed what is already spent (%d tokens, %d turns) plus the wrap-up reserve", used, turns)
	}
	if _, err := tx.Exec(ctx, `UPDATE tasks SET token_limit=$1, turn_limit=$2, wrap_tokens=$3, wrap_turns=$4, status=CASE WHEN EXISTS (SELECT 1 FROM questions WHERE task_id=$5 AND status='pending') THEN 'needs_input' ELSE 'running' END, updated_at=now() WHERE id=$5`, l.Tokens, l.Turns, wt, wn, taskID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE runs SET status='queued' WHERE task_id=$1 AND status='deferred'`, taskID); err != nil {
		return err
	}
	if err := addEvent(ctx, tx, taskID, "budget.raised", map[string]any{"tokens": l.Tokens, "turns": l.Turns, "spent": used}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	rt.Hub.Saved(taskID)
	rt.kick()
	return nil
}

var ErrNoTask = errors.New("no such task")
