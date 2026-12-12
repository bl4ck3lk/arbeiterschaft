package runtime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/bl4ck3lk/arbeiterschaft/internal/crypto"
	"github.com/bl4ck3lk/arbeiterschaft/internal/defs"
	"github.com/bl4ck3lk/arbeiterschaft/internal/llm"
	"github.com/bl4ck3lk/arbeiterschaft/internal/tools"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	errKilled    = errors.New("process stopped")
	errCancelled = errors.New("cancelled by the owner")
)

type runEntry struct {
	task   string
	cancel context.CancelCauseFunc
}

// Runtime owns task execution.
type Runtime struct {
	DB    *pgxpool.Pool
	Keys  *crypto.Keyring
	Hub   *Hub
	Tools *tools.Registry
	// NewClient builds a model client. Tests replace it with a scripted model.
	NewClient func(Profile) (llm.Client, error)
	// ScriptedEnabled allows "scripted" connections (fixture builds only).
	ScriptedEnabled bool
	// LeaseTTL is how long a worker claim lasts without a heartbeat.
	LeaseTTL    time.Duration
	PollEvery   time.Duration
	ToolTimeout time.Duration
	// MaxDepth limits delegation depth. TriggerCap is each new task's cap on triggered runs.
	MaxDepth   int
	TriggerCap int
	// afterSlot is a test hook that runs after a trigger slot is reserved, before the follow-up is enqueued.
	afterSlot func() error
	// afterToolFinish is a test hook that runs after a tool result is saved, before the agent is told.
	afterToolFinish func()

	id      string
	base    context.Context
	kill    context.CancelCauseFunc
	wg      sync.WaitGroup
	wmu     sync.Mutex
	waiters map[int64]chan struct{}
	rmu     sync.Mutex
	running map[int64]runEntry
}

func New(db *pgxpool.Pool, keys *crypto.Keyring, scripted bool) *Runtime {
	rt := &Runtime{DB: db, Keys: keys, Hub: NewHub(), ScriptedEnabled: scripted, LeaseTTL: 30 * time.Second, PollEvery: 5 * time.Second, ToolTimeout: defaultToolTimeout, MaxDepth: 3, TriggerCap: 5, id: newID(),
		Tools: tools.NewRegistry(db, keys), waiters: map[int64]chan struct{}{}, running: map[int64]runEntry{}}
	rt.base, rt.kill = context.WithCancelCause(context.Background())
	rt.NewClient = func(p Profile) (llm.Client, error) {
		return llm.New(llm.Config{Format: p.Format, BaseURL: p.BaseURL, Key: p.Key})
	}
	return rt
}

// Wait blocks until background executions finish (used by tests).
func (rt *Runtime) Wait() { rt.wg.Wait() }

// Kill stops all work at once and writes nothing, like a crash. Tests use it.
func (rt *Runtime) Kill() { rt.kill(errKilled) }

// Start runs the worker loop: it claims queued runs, and runs whose worker
// stopped renewing its lease, until ctx ends.
func (rt *Runtime) Start(ctx context.Context) {
	// Runs left by a stopped process are claimed again when their lease expires.
	rt.kick()
	go func() {
		t := time.NewTicker(rt.PollEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				rt.kick()
			}
		}
	}()
}

func newID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func addEvent(ctx context.Context, tx pgx.Tx, task, typ string, payload any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO task_events (task_id, type, payload) VALUES ($1,$2,$3)`, task, typ, b)
	return err
}

func addEventID(ctx context.Context, tx pgx.Tx, task, typ string, payload any) (int64, error) {
	b, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	var id int64
	err = tx.QueryRow(ctx, `INSERT INTO task_events (task_id, type, payload) VALUES ($1,$2,$3) RETURNING id`, task, typ, b).Scan(&id)
	return id, err
}

// CreateTaskOpts configures a new task. When Questions is non-empty, the task runs as a single-pass
// System One decision without a saved agent definition. Otherwise Agent (default "main") is used.
type CreateTaskOpts struct {
	Input     string
	Agent     string
	Questions map[string]llm.Question
	Limits    *Limits
	Profile   string
}

// CreateTask saves a task with its root run. A worker then claims the run.
// A nil override uses the app defaults from Settings.
func (rt *Runtime) CreateTask(ctx context.Context, input string, override *Limits, profile string) (string, error) {
	return rt.CreateTaskWithOptions(ctx, CreateTaskOpts{Input: input, Agent: "main", Limits: override, Profile: profile})
}

// CreateTaskWithOptions saves a standard or decision task with its root run.
func (rt *Runtime) CreateTaskWithOptions(ctx context.Context, opts CreateTaskOpts) (string, error) {
	input := strings.TrimSpace(opts.Input)
	if input == "" {
		return "", errors.New("task input is empty")
	}
	if len(input) > 20000 {
		return "", errors.New("task input is too long")
	}
	var agentName string
	var questionsJSON []byte
	var isDecision bool

	if len(opts.Questions) > 0 {
		if opts.Agent != "" && opts.Agent != "decision" {
			return "", errors.New("cannot specify both an agent and ad-hoc questions")
		}
		norm, probs := defs.ValidateQuestions(opts.Questions)
		if len(probs) > 0 {
			return "", errors.New(strings.Join(probs, "; "))
		}
		var err error
		if questionsJSON, err = json.Marshal(norm); err != nil {
			return "", err
		}
		agentName = "decision"
		isDecision = true
		if opts.Profile == "" {
			if _, err := rt.ChooseDecisionProfile(ctx, "decision", ""); err != nil {
				return "", err
			}
		} else {
			p, err := rt.LoadProfile(ctx, opts.Profile)
			if err != nil {
				return "", fmt.Errorf("task model is unavailable: %w", err)
			}
			if !p.IsDecision() {
				return "", fmt.Errorf("profile %q is not a System One decision model; choose a decision model in Settings", p.Name)
			}
		}
	} else {
		agentName = strings.TrimSpace(opts.Agent)
		if agentName == "" {
			agentName = "main"
		}
		def, _, err := defs.Current(ctx, rt.DB, "agent", agentName)
		if err != nil {
			return "", err
		}
		isDecision = len(def.Questions) > 0
		if isDecision {
			if opts.Profile == "" {
				if _, err := rt.ChooseDecisionProfile(ctx, agentName, def.ModelProfile); err != nil {
					return "", err
				}
			} else {
				p, err := rt.LoadProfile(ctx, opts.Profile)
				if err != nil {
					return "", fmt.Errorf("task model is unavailable: %w", err)
				}
				if !p.IsDecision() {
					return "", fmt.Errorf("profile %q is not a System One decision model; choose a decision model in Settings", p.Name)
				}
			}
		} else {
			if opts.Profile == "" {
				choice, err := rt.ChooseProfile(ctx, agentName, def.ModelProfile)
				if err != nil {
					return "", err
				}
				var mode string
				if err := rt.DB.QueryRow(ctx, `SELECT CASE WHEN c.api_format='systemone' THEN 'decision' ELSE p.mode END FROM profiles p JOIN connections c ON c.id=p.connection_id WHERE p.name=$1`, choice.Name).Scan(&mode); err != nil {
					return "", err
				}
				if mode == "decision" {
					return "", fmt.Errorf("profile %q is a System One decision model and can only be used on decision tasks or decision agents", choice.Name)
				}
			} else {
				p, err := rt.LoadProfile(ctx, opts.Profile)
				if err != nil {
					return "", fmt.Errorf("task model is unavailable: %w", err)
				}
				if p.IsDecision() {
					return "", fmt.Errorf("profile %q is a System One decision model and can only be used on decision tasks or decision agents", p.Name)
				}
			}
		}
	}

	lim, err := rt.DefaultLimits(ctx)
	if err != nil {
		return "", err
	}
	if opts.Limits != nil {
		lim = *opts.Limits
	}
	if err := lim.Validate(); err != nil {
		return "", err
	}
	wt, wn := wrapReserve(lim)
	id := newID()
	title := input
	if i := strings.IndexByte(title, '\n'); i >= 0 {
		title = title[:i]
	}
	title, _ = cutText(title, 80)
	tx, err := rt.DB.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	var qArg any
	if len(questionsJSON) > 0 {
		qArg = questionsJSON
	}
	if _, err := tx.Exec(ctx, `INSERT INTO tasks (id, title, input, token_limit, turn_limit, wrap_tokens, wrap_turns, trigger_cap, model_profile, questions) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		id, title, input, lim.Tokens, lim.Turns, wt, wn, rt.TriggerCap, opts.Profile, qArg); err != nil {
		return "", err
	}
	var runID int64
	if err := tx.QueryRow(ctx, `INSERT INTO runs (task_id, agent) VALUES ($1,$2) RETURNING id`, id, agentName).Scan(&runID); err != nil {
		return "", err
	}
	ev := map[string]any{"input": input, "run": runID, "limits": lim, "agent": agentName}
	if isDecision {
		ev["is_decision"] = true
	}
	if err := addEvent(ctx, tx, id, "task.created", ev); err != nil {
		return "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	rt.kick()
	return id, nil
}

// kick claims every claimable run and starts it.
func (rt *Runtime) kick() {
	rt.wg.Add(1)
	go func() {
		defer rt.wg.Done()
		rt.reapDelegates(rt.base)
		for rt.dispatchTrigger(rt.base) {
		}
		for rt.base.Err() == nil {
			taskID, runID, owner, ok := rt.claim(rt.base)
			if !ok {
				return
			}
			rt.wg.Add(1)
			go func() {
				defer rt.wg.Done()
				rt.execute(taskID, runID, owner)
			}()
		}
	}()
}

// claim takes one queued run, or one whose lease expired, in one statement.
func (rt *Runtime) claim(ctx context.Context) (string, int64, string, bool) {
	var taskID string
	var runID int64
	// Skip runs this process still runs, even if a stalled heartbeat let the lease lapse.
	rt.rmu.Lock()
	mine := make([]int64, 0, len(rt.running))
	for id := range rt.running {
		mine = append(mine, id)
	}
	rt.rmu.Unlock()
	owner := newOwner(rt.id)
	err := rt.DB.QueryRow(ctx, `UPDATE runs SET status='running', claimed_by=$1, lease_until=now()+$2::interval
		WHERE id = (SELECT id FROM runs WHERE kind <> 'delegate' AND NOT (id = ANY($3)) AND (status='queued' OR (status='running' AND lease_until < now()))
		            ORDER BY id FOR UPDATE SKIP LOCKED LIMIT 1) RETURNING task_id, id`,
		owner, fmt.Sprintf("%d milliseconds", rt.LeaseTTL.Milliseconds()), mine).Scan(&taskID, &runID)
	if err != nil {
		return "", 0, "", false
	}
	return taskID, runID, owner, true
}

// Cancel ends a task: its runs stop and a pending approval is denied.
func (rt *Runtime) Cancel(ctx context.Context, taskID string) error {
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
	case "completed", "completed_with_errors", "failed", "cancelled":
		return errors.New("the task already ended")
	}
	tx.Exec(ctx, `UPDATE runs SET status='cancelled', finished_at=now() WHERE task_id=$1 AND status IN ('queued','running','deferred','paused')`, taskID)
	tx.Exec(ctx, `UPDATE questions SET status='cancelled' WHERE task_id=$1 AND status='pending'`, taskID)
	tx.Exec(ctx, `UPDATE trigger_deliveries SET status='skipped', skipped_cause='the task was cancelled' WHERE task_id=$1 AND status='pending'`, taskID)
	tx.Exec(ctx, `UPDATE tool_invocations SET status='denied', error='task cancelled', decided_at=now() WHERE task_id=$1 AND status='pending'`, taskID)
	tx.Exec(ctx, `UPDATE tasks SET status='cancelled', updated_at=now() WHERE id=$1`, taskID)
	if err := addEvent(ctx, tx, taskID, "task.cancelled", map[string]any{}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	rt.rmu.Lock()
	for _, e := range rt.running {
		if e.task == taskID {
			e.cancel(errCancelled)
		}
	}
	rt.rmu.Unlock()
	rt.Hub.Saved(taskID)
	return nil
}

func (rt *Runtime) appendMsg(ctx context.Context, runID int64, m llm.Message) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	_, err = rt.DB.Exec(ctx, `INSERT INTO run_messages (run_id, seq, message)
		SELECT $1, COALESCE(max(seq)+1, 0), $2 FROM run_messages WHERE run_id=$1`, runID, b)
	return err
}

func (rt *Runtime) loadMsgs(ctx context.Context, runID int64) ([]llm.Message, error) {
	rows, err := rt.DB.Query(ctx, `SELECT message FROM run_messages WHERE run_id=$1 ORDER BY seq`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []llm.Message
	for rows.Next() {
		var b []byte
		var m llm.Message
		if err := rows.Scan(&b); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(b, &m); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// reconcile settles what a stopped worker left open. Each unsettled
// reservation is charged in full and labeled estimated, and each running
// attempt is marked Interrupted. It returns the last interrupted attempt.
func (rt *Runtime) reconcile(ctx context.Context, taskID string, runID int64) (int64, error) {
	tx, err := rt.DB.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `UPDATE reservations SET status='settled', spent_tokens=tokens, estimated=true, settled_at=now() WHERE run_id=$1 AND status='reserved'`, runID); err != nil {
		return 0, err
	}
	rows, err := tx.Query(ctx, `UPDATE attempts SET status='interrupted', interrupted=true, usage_estimated=true, finished_at=now(), error='the worker stopped during the call'
		WHERE run_id=$1 AND status='running' RETURNING id`, runID)
	if err != nil {
		return 0, err
	}
	var last int64
	var ids []int64
	for rows.Next() {
		rows.Scan(&last)
		ids = append(ids, last)
	}
	rows.Close()
	for _, id := range ids {
		addEvent(ctx, tx, taskID, "attempt.interrupted", map[string]any{"attempt": id, "cause": "restart"})
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	if len(ids) > 0 {
		rt.Hub.Saved(taskID)
		for _, id := range ids {
			rt.Hub.EndLive(taskID, id)
		}
	}
	return last, nil
}

// execute runs one claimed run: model calls and tool calls until it answers.
func (rt *Runtime) execute(taskID string, runID int64, owner string) {
	ctx, cancel := context.WithCancelCause(withOwner(rt.base, owner))
	defer cancel(nil)
	rt.rmu.Lock()
	rt.running[runID] = runEntry{taskID, cancel}
	rt.rmu.Unlock()
	defer func() {
		rt.rmu.Lock()
		delete(rt.running, runID)
		rt.rmu.Unlock()
	}()
	// Cancel commits its statuses first, then looks for a registered execution. This check runs after
	// registering, so one of the two always sees the other: a cancel that came before is seen here.
	var status, claimedBy string
	if err := rt.DB.QueryRow(ctx, `SELECT status, COALESCE(claimed_by,'') FROM runs WHERE id=$1`, runID).Scan(&status, &claimedBy); err != nil || status != "running" || claimedBy != owner {
		return
	}
	// Renew the lease while this worker lives. A killed worker stops renewing.
	hbDone := make(chan struct{})
	defer close(hbDone)
	go func() {
		t := time.NewTicker(rt.LeaseTTL / 3)
		defer t.Stop()
		lastOK := time.Now()
		for {
			select {
			case <-hbDone:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				ttl := fmt.Sprintf("%d milliseconds", rt.LeaseTTL.Milliseconds())
				// The executing run first. Renewing a delegate's lease must not hide that this run was lost.
				tag, err := rt.DB.Exec(ctx, `UPDATE runs SET lease_until=now()+$2::interval WHERE id=$1 AND claimed_by=$3 AND status='running'`, runID, ttl, owner)
				switch {
				case ctx.Err() != nil:
					return
				case err == nil && tag.RowsAffected() == 0:
					log.Printf("run %d: lease lost, stopping this worker", runID)
					cancel(errKilled) // another worker owns this run now
					return
				case err == nil:
					lastOK = time.Now()
					// Delegates run inside this worker, under the same claim.
					rt.DB.Exec(ctx, `UPDATE runs SET lease_until=now()+$2::interval WHERE task_id=$1 AND kind='delegate' AND claimed_by=$3 AND status='running'`, taskID, ttl, owner)
				case time.Since(lastOK) > rt.LeaseTTL:
					// The lease may have lapsed and another worker may have claimed the run. Stop writing.
					cancel(errKilled)
					return
				}
				// Delegates run inside this worker, so their leases follow the root run's.
				rt.DB.Exec(ctx, `UPDATE runs SET lease_until=now()+$2::interval WHERE task_id=$1 AND kind='delegate' AND claimed_by=$3 AND status='running'`, taskID, ttl, rt.id)
			}
		}
	}()
	rt.loop(ctx, taskID, runID)
}

func (rt *Runtime) loop(ctx context.Context, taskID string, runID int64) {
	bg := context.WithoutCancel(ctx)
	var attemptID int64
	var agent, kind string
	var depth int
	var input string
	var taskQuestions []byte
	if err := rt.DB.QueryRow(ctx, `SELECT r.agent, r.kind, r.depth, COALESCE(r.input, t.input), t.questions FROM runs r JOIN tasks t ON t.id=r.task_id WHERE r.id=$1`, runID).
		Scan(&agent, &kind, &depth, &input, &taskQuestions); err != nil {
		log.Printf("run %d: %v", runID, err)
		return
	}
	// fail ends the run with an error, unless the owner cancelled first. A failed
	// root run fails the task. A failed delegation returns to its caller, and a
	// failed follow-up is counted when the task settles.
	fail := func(err error) {
		if context.Cause(ctx) == errKilled {
			return
		}
		msg, _ := cutText(err.Error(), 2000) // PostgreSQL rejects NUL and invalid UTF-8 in text
		tx, e := rt.DB.Begin(bg)
		if e != nil {
			log.Printf("task %s: %v", taskID, e)
			return
		}
		defer tx.Rollback(bg)
		if attemptID != 0 {
			defer rt.Hub.EndLive(taskID, attemptID) // live text ends even when the failure itself cannot be saved
		}
		saveErr := func(e error) { log.Printf("task %s: saving the failure: %v", taskID, e) }
		// A worker that lost the run must not fail it for the worker that owns it now.
		if _, e := tx.Exec(bg, `SELECT 1 FROM tasks WHERE id=$1 FOR UPDATE`, taskID); e != nil {
			log.Printf("task %s: %v", taskID, e)
			return
		}
		if ok, e := holdClaim(bg, tx, runID); e != nil || !ok {
			return
		}
		// An attempt or reservation still open belongs to this failed run. Close them, so no
		// phantom spend stays reserved. Without a reported usage the full reservation is charged, labeled estimated.
		for _, st := range []struct {
			q    string
			args []any
		}{
			{`UPDATE reservations SET status='settled', spent_tokens=tokens, estimated=true, settled_at=now() WHERE run_id=$1 AND status='reserved'`, []any{runID}},
			{`UPDATE attempts SET status='failed', usage_estimated=true, error=$1, finished_at=now() WHERE run_id=$2 AND status='running'`, []any{msg, runID}},
			{`UPDATE runs SET status='failed', error=$1, finished_at=now() WHERE id=$2 AND status='running'`, []any{msg, runID}},
			// A question from a failed run can never be answered into it. Leave none pending.
			{`UPDATE questions SET status='cancelled' WHERE run_id=$1 AND status='pending'`, []any{runID}},
			{`UPDATE tasks SET status='running', updated_at=now() WHERE id=$1 AND status='needs_input'
				AND NOT EXISTS (SELECT 1 FROM questions WHERE task_id=$1 AND status='pending')`, []any{taskID}},
		} {
			if _, e := tx.Exec(bg, st.q, st.args...); e != nil {
				saveErr(e)
				return
			}
		}
		switch kind {
		case "root":
			if _, e := tx.Exec(bg, `UPDATE tasks SET status='failed', updated_at=now() WHERE id=$1 AND status IN ('running','needs_input','paused','budget_exhausted')`, taskID); e != nil {
				saveErr(e)
				return
			}
			// The task has ended. Stop what is still outstanding, like Cancel does, so nothing goes on
			// spending budget or waits for an approval nobody can cancel.
			for _, q := range []string{
				`UPDATE runs SET status='cancelled', finished_at=now() WHERE task_id=$1 AND id <> $2 AND status IN ('queued','running','deferred')`,
				`UPDATE tool_invocations SET status='denied', error='task failed', decided_at=now() WHERE task_id=$1 AND status='pending'`,
				`UPDATE trigger_deliveries SET status='skipped', skipped_cause='the task failed' WHERE task_id=$1 AND status='pending'`,
			} {
				args := []any{taskID}
				if strings.Contains(q, "$2") {
					args = append(args, runID)
				}
				if _, e := tx.Exec(bg, q, args...); e != nil {
					saveErr(e)
					return
				}
			}
			if e := addEvent(bg, tx, taskID, "task.failed", map[string]any{"error": msg, "run": runID}); e != nil {
				saveErr(e)
				return
			}
		default:
			if e := addEvent(bg, tx, taskID, "run.failed", map[string]any{"error": msg, "run": runID, "agent": agent, "kind": kind}); e != nil {
				saveErr(e)
				return
			}
			if kind == "followup" {
				settleTask(bg, tx, taskID)
			}
		}
		if tx.Commit(bg) == nil {
			rt.Hub.Saved(taskID)
			if kind == "root" {
				rt.rmu.Lock()
				for id, e := range rt.running {
					if e.task == taskID && id != runID {
						e.cancel(errCancelled)
					}
				}
				rt.rmu.Unlock()
			}
		}
	}

	prevInterrupted, err := rt.reconcile(bg, taskID, runID)
	if err != nil {
		fail(err)
		return
	}
	if prevInterrupted == 0 {
		// After a Retry, the first new attempt links to the failed one.
		var lastID int64
		var lastStatus string
		if rt.DB.QueryRow(bg, `SELECT id, status FROM attempts WHERE run_id=$1 ORDER BY id DESC LIMIT 1`, runID).Scan(&lastID, &lastStatus) == nil && (lastStatus == "failed" || lastStatus == "interrupted") {
			prevInterrupted = lastID
		}
	}
	// Definitions are pinned when the run first starts: a resumed run reads the saved revisions.
	// The model choice and the tools are resolved again, so the owner can fix a broken model and resume.
	var bundle defs.Bundle
	if kind == "root" && len(taskQuestions) > 0 {
		var qs map[string]llm.Question
		if err := json.Unmarshal(taskQuestions, &qs); err != nil {
			fail(fmt.Errorf("invalid decision questions: %w", err))
			return
		}
		norm, probs := defs.ValidateQuestions(qs)
		if len(probs) > 0 {
			fail(errors.New(strings.Join(probs, "; ")))
			return
		}
		bundle = defs.Bundle{Agent: defs.Def{Kind: "agent", Name: agent, Questions: norm}}
	} else {
		bundle, err = rt.bundleFor(ctx, runID, agent)
		if err != nil {
			fail(err)
			return
		}
	}
	def := bundle.Agent
	isDecision := len(def.Questions) > 0

	var choice ProfileChoice
	var prof Profile
	if isDecision {
		choice, err = rt.ChooseDecisionRunProfile(ctx, taskID, kind, def.Name, def.ModelProfile)
		if err == nil {
			prof, err = rt.LoadProfile(ctx, choice.Name)
		}
		if err == nil && !prof.IsDecision() {
			err = fmt.Errorf("profile %q is not a System One decision model; configure one in Settings", prof.Name)
		}
		if err != nil {
			if kind == "delegate" && def.OnMissingDecisionModel == "skip" {
				if sErr := rt.skipDecisionDelegate(bg, taskID, runID, agent, err.Error()); sErr != nil {
					fail(sErr)
				}
				return
			}
			fail(err)
			return
		}
	} else {
		choice, err = rt.ChooseRunProfile(ctx, taskID, kind, def.Name, def.ModelProfile)
		if err != nil {
			fail(err)
			return
		}
		prof, err = rt.LoadProfile(ctx, choice.Name)
		if err != nil {
			fail(err)
			return
		}
		if prof.IsDecision() {
			fail(errors.New("System One decision models can only be used on decision tasks and decision agents"))
			return
		}
	}
	if prof.Format == "scripted" && !rt.ScriptedEnabled {
		fail(errors.New("scripted connections are disabled in this build"))
		return
	}
	var assigned map[string]*tools.Tool
	var offered []llm.ToolDef
	var down []string
	if !isDecision {
		assigned, err = rt.Tools.Lookup(ctx, def.Tools)
		if err != nil {
			fail(err)
			return
		}
		for _, id := range def.Tools {
			if t := assigned[id]; t.Available {
				offered = append(offered, t.Def())
			} else {
				down = append(down, fmt.Sprintf("%s (%s)", id, t.ModelNote)) // never t.Reason: it can carry text from a remote server
			}
		}
		assigned["ask_owner"] = rt.askTool(taskID, runID)
		offered = append(offered, assigned["ask_owner"].Def())
		if len(def.Delegates) > 0 {
			assigned["delegate"] = rt.delegateTool(taskID, runID, depth, def.Delegates)
			offered = append(offered, assigned["delegate"].Def())
		}
		if len(bundle.Skills) > 0 && !bundle.IsEagerSkills() {
			assigned["load_skill"] = rt.loadSkillTool(bundle)
			offered = append(offered, assigned["load_skill"].Def())
		}
		if len(bundle.Skills) > 0 && (!bundle.IsEagerSkills() || bundle.HasSkillResources()) {
			assigned["load_skill_resource"] = rt.loadSkillResourceTool(bundle)
			offered = append(offered, assigned["load_skill_resource"].Def())
		}
	}
	system := bundle.System()
	if !isDecision && def.ResultSchema != nil {
		if b, err := json.Marshal(def.ResultSchema); err == nil {
			system += "\n\nYour final answer must be one JSON value that matches this JSON Schema, with no text before or after it:\n" + string(b)
		}
	}
	if len(down) > 0 {
		system += "\n\nThese assigned tools are unavailable right now: " + strings.Join(down, "; ") + ". Do not call them."
	}
	// The run pins what it runs with. If that cannot be saved, the run must not start without it.
	var revPtr *int64
	if bundle.AgentRev > 0 {
		revPtr = &bundle.AgentRev
	}
	if _, err := rt.DB.Exec(ctx, `UPDATE runs SET definition_revision=$1, snapshot=$2 WHERE id=$3`, revPtr, bundle.Snapshot(prof.Name, prof.Model), runID); err != nil {
		fail(fmt.Errorf("saving the definition snapshot: %w", err))
		return
	}
	client, err := rt.NewClient(prof)
	if err != nil {
		fail(err)
		return
	}

	msgs, err := rt.loadMsgs(ctx, runID)
	if err != nil {
		fail(err)
		return
	}
	if len(msgs) == 0 {
		msgs = []llm.Message{{Role: "user", Text: input}}
		if err := rt.appendMsg(ctx, runID, msgs[0]); err != nil {
			fail(err)
			return
		}
	}
	// Owner messages are taken at the top of the loop below, after this check of the saved history.
	// Taking them first would put a user message after an unanswered tool call and hide it.
	// Find the last assistant message. Tool replies may follow it, and some of its calls may still be unanswered.
	lastA := len(msgs) - 1
	for lastA >= 0 && msgs[lastA].Role == "tool" {
		lastA--
	}
	if lastA >= 0 && msgs[lastA].Role == "assistant" {
		// Only replies after that message count. An earlier turn can reuse a call id.
		have := map[string]bool{}
		for _, m := range msgs[lastA+1:] {
			have[m.ToolCallID] = true
		}
		for _, tc := range msgs[lastA].ToolCalls {
			if have[tc.ID] {
				continue
			}
			// The run stopped between a tool call and its saved result. Settle each open call.
			res := rt.recoverCall(ctx, taskID, runID, def, assigned, tc)
			if ctx.Err() != nil {
				return
			}
			tm := llm.Message{Role: "tool", ToolCallID: tc.ID, Text: res}
			if err := rt.appendMsg(bg, runID, tm); err != nil {
				fail(err)
				return
			}
			msgs = append(msgs, tm)
		}
		// An answer with no calls: the owner resumed the task or sent a message. A waiting owner
		// message is the next user turn, so it needs no resume note before it.
		var nudged bool
		rt.DB.QueryRow(bg, `SELECT EXISTS (SELECT 1 FROM task_nudges WHERE task_id=$1 AND status='pending')`, taskID).Scan(&nudged)
		if len(msgs[lastA].ToolCalls) == 0 && !(kind == "root" && nudged) {
			m := llm.Message{Role: "user", Text: "The task was resumed. Continue from where you left off."}
			msgs = append(msgs, m)
			if err := rt.appendMsg(ctx, runID, m); err != nil {
				fail(err)
				return
			}
		}
	}

	interrupted := 0
	var prior *priorCall // the last call's reported input size, for the next estimate
	for {
		if kind == "delegate" {
			// The caller waits inside this worker, so a delegate cannot park. It waits here, and the caller
			// meets the pause at its own next model call.
			for ctx.Err() == nil && rt.taskPaused(ctx, taskID) {
				select {
				case <-time.After(300 * time.Millisecond):
				case <-ctx.Done():
				}
			}
			if ctx.Err() != nil {
				return
			}
		} else if rt.parkIfPaused(bg, taskID, runID) {
			return
		}
		if kind == "root" && !isDecision {
			nm, err := rt.takeNudges(bg, taskID, runID)
			if errors.Is(err, errLostClaim) {
				return
			}
			if err != nil {
				fail(err)
				return
			}
			msgs = append(msgs, nm...)
		}
		// Resolve at the call boundary, after pending tool results are saved.
		var next ProfileChoice
		var updated Profile
		if isDecision {
			next, err = rt.ChooseDecisionRunProfile(ctx, taskID, kind, def.Name, def.ModelProfile)
			if err == nil {
				updated, err = rt.LoadProfile(ctx, next.Name)
			}
			if err == nil && !updated.IsDecision() {
				err = fmt.Errorf("profile %q is not a System One decision model; configure one in Settings", updated.Name)
			}
			if err != nil {
				if kind == "delegate" && def.OnMissingDecisionModel == "skip" {
					if sErr := rt.skipDecisionDelegate(bg, taskID, runID, agent, err.Error()); sErr != nil {
						fail(sErr)
					}
					return
				}
				fail(err)
				return
			}
		} else {
			next, err = rt.ChooseRunProfile(ctx, taskID, kind, def.Name, def.ModelProfile)
			if err != nil {
				fail(err)
				return
			}
			updated, err = rt.LoadProfile(ctx, next.Name)
			if err != nil {
				fail(err)
				return
			}
			if updated.IsDecision() {
				fail(errors.New("System One decision models can only be used on decision tasks and decision agents"))
				return
			}
		}
		if updated != prof {
			if updated.Format == "scripted" && !rt.ScriptedEnabled {
				fail(errors.New("scripted connections are disabled in this build"))
				return
			}
			client, err = rt.NewClient(updated)
			if err != nil {
				fail(err)
				return
			}
			prof = updated
			prior = nil // token estimates from another model do not apply
		}
		estSystem := system
		if isDecision {
			if qb, err := json.Marshal(def.Questions); err == nil {
				estSystem += "\n" + string(qb)
			}
		}
		est := estimate(prior, estSystem, msgs, offered)
		resID, ok, err := rt.reserve(ctx, taskID, runID, est, false)
		if errors.Is(err, errLostClaim) {
			return
		}
		if err != nil {
			fail(err)
			return
		}
		wrap := false
		if !ok {
			if kind == "delegate" {
				// A delegate does not use the wrap-up reserve. It reports back, and the
				// caller's next reservation decides what happens to the task.
				fail(errors.New("the task budget is exhausted"))
				return
			}
			if isDecision {
				// A single-pass decision cannot write a prose progress note.
				rt.exhaust(bg, taskID, runID, false)
				return
			}
			// Ordinary work no longer fits above the reserve. One wrap-up call may use the reserve.
			resID, ok, err = rt.reserve(ctx, taskID, runID, estimate(prior, system, msgs, offered), true)
			if errors.Is(err, errLostClaim) {
				return
			}
			if err != nil {
				fail(err)
				return
			}
			wrap = true
			if !ok {
				rt.exhaust(bg, taskID, runID, false)
				return
			}
		}
		req := llm.Request{Model: prof.Model, System: system, MaxTokens: maxOutput, Messages: msgs, Tools: offered}
		if isDecision {
			req.Questions = def.Questions
			req.NoTools = true
		} else if wrap {
			req.NoTools = true // the history holds tool calls, so providers still need the definitions
			req.System += "\n\nThe task budget is nearly used up. Do not call tools. Write a short progress note: what is done and what remains."
		}
		sentBytes := requestBytes(estSystem, req.Messages, req.Tools)
		var retryOf *int64
		if prevInterrupted != 0 {
			retryOf = &prevInterrupted
		}
		if err := rt.DB.QueryRow(ctx, `INSERT INTO attempts (run_id, profile, model, retry_of) VALUES ($1,$2,$3,$4) RETURNING id`,
			runID, prof.Name, prof.Model, retryOf).Scan(&attemptID); err != nil {
			fail(err)
			return
		}
		rt.DB.Exec(ctx, `UPDATE reservations SET attempt_id=$1 WHERE id=$2`, attemptID, resID)
		aid := attemptID
		resp, err := client.Stream(ctx, req, func(s string) { rt.Hub.Delta(taskID, aid, s) })
		if err != nil {
			cause := context.Cause(ctx)
			if cause == errKilled {
				return // like a crash: the reservation stays open for reconciliation
			}
			// No usage was reported: charge the full reservation, labeled estimated.
			status, isInterrupted := "failed", false
			switch {
			case cause == errCancelled:
				status = "cancelled"
			case llm.IsRetryable(err):
				status, isInterrupted = "interrupted", true
			}
			tx, e := rt.DB.Begin(bg)
			if e != nil {
				fail(e)
				return
			}
			saved := settle(bg, tx, resID, nil)
			if saved == nil {
				_, saved = tx.Exec(bg, `UPDATE attempts SET status=$1, interrupted=$2, usage_estimated=true, error=$3, finished_at=now() WHERE id=$4`, status, isInterrupted, err.Error(), attemptID)
			}
			if saved == nil && isInterrupted {
				saved = addEvent(bg, tx, taskID, "attempt.interrupted", map[string]any{"attempt": attemptID, "cause": err.Error()})
			}
			if saved == nil {
				saved = tx.Commit(bg)
			}
			if saved != nil {
				tx.Rollback(bg)
				fail(fmt.Errorf("saving the failed call: %w", saved)) // closes the open attempt and reservation itself
				return
			}
			rt.Hub.Saved(taskID)
			rt.Hub.EndLive(taskID, attemptID)
			if cause == errCancelled {
				return
			}
			if isInterrupted && interrupted < maxInterrupted {
				interrupted++
				prevInterrupted = attemptID
				continue // retry as a new linked attempt; it draws from the same budget
			}
			fail(fmt.Errorf("model call failed: %w", err))
			return
		}
		interrupted, prevInterrupted = 0, 0
		prior = nil
		if resp.Usage != nil {
			prior = &priorCall{bytes: sentBytes, input: int64(resp.Usage.Input)}
		}
		resp.Text, _ = cutText(resp.Text, 1<<20) // PostgreSQL rejects NUL and invalid UTF-8 in text and jsonb
		var calls []string
		if isDecision {
			resp.ToolCalls = nil
		} else {
			for i, c := range resp.ToolCalls {
				resp.ToolCalls[i] = cleanCall(c)
				calls = append(calls, resp.ToolCalls[i].Name)
			}
		}
		tx, err := rt.DB.Begin(bg)
		if err != nil {
			fail(err)
			return
		}
		// abort rolls back first: this transaction holds the reservation row, and fail() needs it.
		abort := func(e error) {
			tx.Rollback(bg)
			fail(e)
		}
		// Lock the task row, then check that this execution still owns the run, so a stale worker saves nothing.
		if _, e := tx.Exec(bg, `SELECT 1 FROM tasks WHERE id=$1 FOR UPDATE`, taskID); e != nil {
			abort(e)
			return
		}
		if ok, e := holdClaim(bg, tx, runID); e != nil {
			abort(e)
			return
		} else if !ok {
			tx.Rollback(bg)
			rt.closeCancelledCall(bg, runID, resID, attemptID, resp.Usage)
			return
		}
		var in, out *int
		if resp.Usage != nil {
			in, out = &resp.Usage.Input, &resp.Usage.Output
		}
		if err := settle(bg, tx, resID, resp.Usage); err != nil {
			abort(err)
			return
		}
		step := func(q string, args ...any) bool {
			if _, e := tx.Exec(bg, q, args...); e != nil {
				abort(e)
				return false
			}
			return true
		}
		if !step(`UPDATE attempts SET status='succeeded', input_tokens=$1, output_tokens=$2, usage_estimated=$3, finished_at=now() WHERE id=$4`, in, out, resp.Usage == nil, attemptID) {
			return
		}
		if err := addEvent(bg, tx, taskID, "message", map[string]any{"role": "assistant", "text": resp.Text, "attempt": attemptID, "model": prof.Model, "agent": agent, "run": runID, "tool_calls": calls, "wrap_up": wrap}); err != nil {
			abort(err)
			return
		}
		am := llm.Message{Role: "assistant", Text: resp.Text, ToolCalls: resp.ToolCalls}
		if wrap {
			am.ToolCalls = nil
		}
		ab, _ := json.Marshal(am)
		if !step(`INSERT INTO run_messages (run_id, seq, message) SELECT $1, COALESCE(max(seq)+1, 0), $2 FROM run_messages WHERE run_id=$1`, runID, ab) {
			return
		}
		done := (len(resp.ToolCalls) == 0 && !wrap) || isDecision
		if done && kind == "root" && !isDecision {
			// An owner message that arrived during this call is read first; the run does not finish yet.
			var pend int
			tx.Exec(bg, `SELECT 1 FROM tasks WHERE id=$1 FOR UPDATE`, taskID)
			tx.QueryRow(bg, `SELECT count(*) FROM task_nudges WHERE task_id=$1 AND status='pending'`, taskID).Scan(&pend)
			if pend > 0 {
				done = false
			}
		}
		var resultErr error
		if done {
			// A declared structured result must validate before the run reports success.
			if resultErr = defs.ValidateResult(def.ResultSchema, resp.Text); resultErr != nil {
				done = false
			}
		}
		if done {
			if !step(`UPDATE runs SET status='completed', result=$1, finished_at=now() WHERE id=$2 AND status='running'`, resp.Text, runID) {
				return
			}
			evID, e := addEventID(bg, tx, taskID, "run.completed", map[string]any{"run": runID, "agent": agent, "kind": kind})
			if e != nil {
				abort(e)
				return
			}
			// Trigger rows commit with the saved work, so a crash cannot lose the event.
			if e := insertTriggers(bg, tx, taskID, evID, def, runID); e != nil {
				abort(e)
				return
			}
			if kind != "delegate" {
				settleTask(bg, tx, taskID)
			}
		}
		if err := tx.Commit(bg); err != nil {
			abort(err)
			return
		}
		rt.Hub.Saved(taskID)
		rt.Hub.EndLive(taskID, attemptID)
		if resultErr != nil {
			fail(fmt.Errorf("the result does not match result_schema: %w", resultErr))
			return
		}
		if done {
			rt.kick() // deliver any trigger rows this run saved
			return
		}
		if wrap {
			rt.exhaust(bg, taskID, runID, true)
			return
		}
		msgs = append(msgs, am)
		for _, tc := range resp.ToolCalls {
			if ctx.Err() != nil {
				return
			}
			res := rt.callTool(ctx, taskID, runID, attemptID, def, assigned, tc)
			tm := llm.Message{Role: "tool", ToolCallID: tc.ID, Text: res}
			if ctx.Err() != nil {
				return
			}
			if err := rt.appendMsg(bg, runID, tm); err != nil {
				fail(err)
				return
			}
			msgs = append(msgs, tm)
		}
	}
}

// exhaust parks the run: the task is Budget exhausted until the owner raises
// the limit or cancels. The state is saved, so it survives a restart.
func (rt *Runtime) exhaust(ctx context.Context, taskID string, runID int64, withNote bool) {
	tx, err := rt.DB.Begin(ctx)
	if err != nil {
		return
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT 1 FROM tasks WHERE id=$1 FOR UPDATE`, taskID); err != nil {
		return
	}
	if ok, err := holdClaim(ctx, tx, runID); err != nil || !ok {
		return
	}
	tx.Exec(ctx, `UPDATE runs SET status='deferred' WHERE id=$1 AND status='running'`, runID)
	tx.Exec(ctx, `UPDATE tasks SET status='budget_exhausted', updated_at=now() WHERE id=$1 AND status IN ('running','needs_input','paused')`, taskID)
	addEvent(ctx, tx, taskID, "budget.exhausted", map[string]any{"run": runID, "progress_note": withNote})
	if tx.Commit(ctx) == nil {
		rt.Hub.Saved(taskID)
	}
}

func (rt *Runtime) taskPaused(ctx context.Context, taskID string) bool {
	var st string
	return rt.DB.QueryRow(ctx, `SELECT status FROM tasks WHERE id=$1`, taskID).Scan(&st) == nil && st == "paused"
}

// parkIfPaused parks the run when the task is paused. The check and the parking happen under the task
// row lock, which Resume also takes, so Resume either sees a parked run to queue or runs before the check.
func (rt *Runtime) parkIfPaused(ctx context.Context, taskID string, runID int64) bool {
	tx, err := rt.DB.Begin(ctx)
	if err != nil {
		return false
	}
	defer tx.Rollback(ctx)
	var st string
	if tx.QueryRow(ctx, `SELECT status FROM tasks WHERE id=$1 FOR UPDATE`, taskID).Scan(&st) != nil || st != "paused" {
		return false
	}
	if _, err := tx.Exec(ctx, `UPDATE runs SET status='paused' WHERE id=$1 AND status='running'`, runID); err != nil {
		return false
	}
	return tx.Commit(ctx) == nil
}

// closeCancelledCall settles a model call whose run the owner cancelled before the answer was saved.
// The provider billed the call, so the reservation is charged and the attempt is closed.
// The answer is not saved and no tool runs. A run lost to another worker is left to that worker.
func (rt *Runtime) closeCancelledCall(ctx context.Context, runID, resID, attemptID int64, u *llm.Usage) {
	var st string
	if rt.DB.QueryRow(ctx, `SELECT status FROM runs WHERE id=$1`, runID).Scan(&st) != nil || st != "cancelled" {
		return
	}
	tx, err := rt.DB.Begin(ctx)
	if err != nil {
		return
	}
	defer tx.Rollback(ctx)
	if settle(ctx, tx, resID, u) != nil {
		return
	}
	var in, out *int
	if u != nil {
		in, out = &u.Input, &u.Output
	}
	tx.Exec(ctx, `UPDATE attempts SET status='succeeded', input_tokens=$1, output_tokens=$2, usage_estimated=$3, finished_at=now() WHERE id=$4 AND status='running'`, in, out, u == nil, attemptID)
	tx.Commit(ctx)
}

// bundleFor returns the definitions a run uses: the saved revisions when the run already started once,
// the current ones when it starts now.
func (rt *Runtime) bundleFor(ctx context.Context, runID int64, agent string) (defs.Bundle, error) {
	var rev *int64
	var snap []byte
	if err := rt.DB.QueryRow(ctx, `SELECT definition_revision, snapshot FROM runs WHERE id=$1`, runID).Scan(&rev, &snap); err == nil && rev != nil && len(snap) > 0 {
		var s struct {
			Agent  string           `json:"agent"`
			Skills map[string]int64 `json:"skill_revisions"`
		}
		if json.Unmarshal(snap, &s) == nil && s.Agent == agent {
			return defs.ResolvePinned(ctx, rt.DB, agent, *rev, s.Skills)
		}
	}
	return defs.Resolve(ctx, rt.DB, agent)
}

// skipDecisionDelegate settles an optional helper decision delegate cleanly when no System One
// decision model is configured and the agent explicitly declared on_missing_decision_model: skip.
func (rt *Runtime) skipDecisionDelegate(ctx context.Context, taskID string, runID int64, agent, reason string) error {
	tx, err := rt.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT 1 FROM tasks WHERE id=$1 FOR UPDATE`, taskID); err != nil {
		return err
	}
	if ok, err := holdClaim(ctx, tx, runID); err != nil {
		return err
	} else if !ok {
		return nil
	}
	resBytes, _ := json.Marshal(map[string]any{"skipped": true, "reason": reason})
	if _, err := tx.Exec(ctx, `UPDATE runs SET status='completed', result=$1, finished_at=now() WHERE id=$2 AND status='running'`, string(resBytes), runID); err != nil {
		return err
	}
	if err := addEvent(ctx, tx, taskID, "decision.skipped", map[string]any{"run": runID, "agent": agent, "reason": reason}); err != nil {
		return err
	}
	if _, err := addEventID(ctx, tx, taskID, "run.completed", map[string]any{"run": runID, "agent": agent, "kind": "delegate", "skipped": true}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	rt.Hub.Saved(taskID)
	return nil
}
