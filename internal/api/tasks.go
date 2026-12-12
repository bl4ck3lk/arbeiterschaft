package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/bl4ck3lk/arbeiterschaft/internal/defs"
	"github.com/bl4ck3lk/arbeiterschaft/internal/llm"
	"github.com/bl4ck3lk/arbeiterschaft/internal/runtime"
)

func (a *API) declaredProfile(ctx context.Context, agent string) (string, bool) {
	d, _, err := defs.Current(ctx, a.RT.DB, "agent", agent)
	if err != nil {
		return "", false
	}
	return d.ModelProfile, true
}

type taskRow struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
	Needs     string    `json:"needs"` // question | approval | ""
}

func (a *API) listTasks(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	rows, err := a.db().Query(r.Context(), `SELECT t.id, t.title, t.status, t.created_at,
		CASE WHEN EXISTS (SELECT 1 FROM questions x WHERE x.task_id=t.id AND x.status='pending') THEN 'question'
		     WHEN EXISTS (SELECT 1 FROM tool_invocations i WHERE i.task_id=t.id AND i.status='pending') THEN 'approval' ELSE '' END
		FROM tasks t
		WHERE ($1 = '' OR position(lower($1) in lower(t.title)) > 0) AND ($2 = '' OR t.status = $2)
		ORDER BY t.created_at DESC LIMIT 200`, q.Get("q"), q.Get("status"))
	if err != nil {
		serverErr(w, err)
		return
	}
	defer rows.Close()
	out := []taskRow{}
	for rows.Next() {
		var t taskRow
		if err := rows.Scan(&t.ID, &t.Title, &t.Status, &t.CreatedAt, &t.Needs); err != nil {
			serverErr(w, err)
			return
		}
		out = append(out, t)
	}
	writeJSON(w, 200, out)
}

func (a *API) createTask(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Input     string                  `json:"input"`
		Agent     string                  `json:"agent"`
		Questions map[string]llm.Question `json:"questions"`
		Limits    *runtime.Limits         `json:"limits"`
		Profile   string                  `json:"model_profile"`
	}
	if !decode(w, r, &in) {
		return
	}
	id, err := a.RT.CreateTaskWithOptions(r.Context(), runtime.CreateTaskOpts{
		Input:     in.Input,
		Agent:     in.Agent,
		Questions: in.Questions,
		Limits:    in.Limits,
		Profile:   in.Profile,
	})
	if err != nil {
		fail(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, 201, map[string]string{"id": id})
}

func (a *API) getTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var t struct {
		ID         string          `json:"id"`
		Title      string          `json:"title"`
		Input      string          `json:"input"`
		Status     string          `json:"status"`
		CreatedAt  time.Time       `json:"created_at"`
		Profile    string          `json:"model_profile"`
		Agent      string          `json:"agent"`
		IsDecision bool            `json:"is_decision"`
		Questions  json.RawMessage `json:"questions,omitempty"`
	}
	if err := a.db().QueryRow(r.Context(), `SELECT t.id, t.title, t.input, t.status, t.created_at, t.model_profile,
		COALESCE((SELECT agent FROM runs WHERE task_id=t.id AND kind='root' ORDER BY id LIMIT 1), 'main')
		FROM tasks t WHERE t.id=$1`, id).
		Scan(&t.ID, &t.Title, &t.Input, &t.Status, &t.CreatedAt, &t.Profile, &t.Agent); err != nil {
		serverErr(w, err)
		return
	}
	questions, err := runtime.TaskQuestions(r.Context(), a.db(), id)
	if err != nil {
		serverErr(w, err)
		return
	}
	t.IsDecision = len(questions) > 0
	t.Questions = questions
	type attempt struct {
		ID          int64   `json:"id"`
		RunID       int64   `json:"run_id"`
		Agent       string  `json:"agent"`
		Profile     string  `json:"profile"`
		Model       string  `json:"model"`
		Status      string  `json:"status"`
		Error       *string `json:"error"`
		In          *int    `json:"input_tokens"`
		Out         *int    `json:"output_tokens"`
		RetryOf     *int64  `json:"retry_of"`
		Interrupted bool    `json:"interrupted"`
		Estimated   bool    `json:"usage_estimated"`
	}
	rows, err := a.db().Query(r.Context(), `SELECT a.id, a.run_id, r.agent, a.profile, a.model, a.status, a.error, a.input_tokens, a.output_tokens, a.retry_of, a.interrupted, a.usage_estimated
		FROM attempts a JOIN runs r ON r.id=a.run_id WHERE r.task_id=$1 ORDER BY a.id`, id)
	if err != nil {
		serverErr(w, err)
		return
	}
	defer rows.Close()
	attempts := []attempt{}
	for rows.Next() {
		var x attempt
		if err := rows.Scan(&x.ID, &x.RunID, &x.Agent, &x.Profile, &x.Model, &x.Status, &x.Error, &x.In, &x.Out, &x.RetryOf, &x.Interrupted, &x.Estimated); err != nil {
			serverErr(w, err)
			return
		}
		attempts = append(attempts, x)
	}
	type invocation struct {
		ID       int64           `json:"id"`
		Tool     string          `json:"tool"`
		Args     json.RawMessage `json:"args"`
		ArgsText string          `json:"args_text"` // exact text for display: a browser's JSON.parse would round large integers
		Hash     string          `json:"args_sha256"`
		Decision string          `json:"decision"`
		Source   string          `json:"decision_source"`
		Rule     json.RawMessage `json:"rule"`
		Status   string          `json:"status"`
		Actor    *string         `json:"actor"`
		Error    *string         `json:"error"`
	}
	irows, err := a.db().Query(r.Context(), `SELECT id, tool, args, args_sha256, decision, decision_source, rule, status, actor, error
		FROM tool_invocations WHERE task_id=$1 ORDER BY id`, id)
	if err != nil {
		serverErr(w, err)
		return
	}
	defer irows.Close()
	invs := []invocation{}
	for irows.Next() {
		var x invocation
		if err := irows.Scan(&x.ID, &x.Tool, &x.Args, &x.Hash, &x.Decision, &x.Source, &x.Rule, &x.Status, &x.Actor, &x.Error); err != nil {
			serverErr(w, err)
			return
		}
		var pretty bytes.Buffer
		if json.Indent(&pretty, x.Args, "", "  ") == nil {
			x.ArgsText = pretty.String()
		} else {
			x.ArgsText = string(x.Args)
		}
		invs = append(invs, x)
	}
	type runInfo struct {
		ID     int64   `json:"id"`
		Agent  string  `json:"agent"`
		Kind   string  `json:"kind"`
		Parent *int64  `json:"parent_run_id"`
		Depth  int     `json:"depth"`
		Status string  `json:"status"`
		Error  *string `json:"error"`
	}
	runs := []runInfo{}
	rrows, err := a.db().Query(r.Context(), `SELECT id, agent, kind, parent_run_id, depth, status, error FROM runs WHERE task_id=$1 ORDER BY id`, id)
	if err != nil {
		serverErr(w, err)
		return
	}
	defer rrows.Close()
	for rrows.Next() {
		var x runInfo
		if err := rrows.Scan(&x.ID, &x.Agent, &x.Kind, &x.Parent, &x.Depth, &x.Status, &x.Error); err != nil {
			serverErr(w, err)
			return
		}
		runs = append(runs, x)
	}
	type question struct {
		ID       int64   `json:"id"`
		RunID    int64   `json:"run_id"`
		Question string  `json:"question"`
		Status   string  `json:"status"`
		Answer   *string `json:"answer"`
	}
	qs := []question{}
	qrows, err := a.db().Query(r.Context(), `SELECT id, run_id, question, status, answer FROM questions WHERE task_id=$1 ORDER BY id`, id)
	if err != nil {
		serverErr(w, err)
		return
	}
	defer qrows.Close()
	for qrows.Next() {
		var x question
		if err := qrows.Scan(&x.ID, &x.RunID, &x.Question, &x.Status, &x.Answer); err != nil {
			serverErr(w, err)
			return
		}
		qs = append(qs, x)
	}
	usage, err := a.RT.TaskUsage(r.Context(), id)
	if err != nil {
		serverErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"task": t, "attempts": attempts, "invocations": invs, "budget": usage, "runs": runs, "questions": qs})
}

type eventRow struct {
	ID      int64           `json:"id"`
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
	At      time.Time       `json:"at"`
}

// stream sends saved events (from PostgreSQL) and live text (not saved).
// A reload gets every saved event, then the live text of any call in progress.
func (a *API) stream(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var exists bool
	if err := a.db().QueryRow(r.Context(), `SELECT EXISTS (SELECT 1 FROM tasks WHERE id=$1)`, id).Scan(&exists); err != nil {
		serverErr(w, err)
		return
	}
	if !exists {
		fail(w, 404, "not found")
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		fail(w, 500, "streaming unsupported")
		return
	}
	last, _ := strconv.ParseInt(r.Header.Get("Last-Event-ID"), 10, 64)
	ch, snapshot, cancel := a.RT.Hub.Subscribe(id)
	defer cancel()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(200)

	send := func(event string, evID int64, v any) {
		b, _ := json.Marshal(v)
		if evID > 0 {
			fmt.Fprintf(w, "id: %d\n", evID)
		}
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
	}
	// Event IDs are allocated before their transactions commit, so one can become visible after a
	// higher one. Every read looks back a window and skips what this connection already sent, so a
	// late commit is still delivered. A reconnect repeats at most one window; the browser drops repeats by ID.
	const lookback = 200
	sent := map[int64]bool{}
	flush := func() bool {
		from := last - lookback
		if from < 0 {
			from = 0
		}
		rows, err := a.db().Query(r.Context(), `SELECT id, type, payload, created_at FROM task_events WHERE task_id=$1 AND id>$2 ORDER BY id`, id, from)
		if err != nil {
			return false
		}
		defer rows.Close()
		for rows.Next() {
			var e eventRow
			if rows.Scan(&e.ID, &e.Type, &e.Payload, &e.At) != nil {
				return false
			}
			if sent[e.ID] {
				continue
			}
			sent[e.ID] = true
			if e.ID > last {
				last = e.ID
			}
			send("saved", e.ID, e)
		}
		for id := range sent {
			if id < last-2*lookback {
				delete(sent, id)
			}
		}
		fl.Flush()
		return true
	}
	if !flush() {
		return
	}
	for att, text := range snapshot {
		send("live", 0, map[string]any{"attempt": att, "text": text})
	}
	fl.Flush()
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case m, open := <-ch:
			if !open {
				return // dropped as too slow; the browser reconnects
			}
			switch m.Kind {
			case "delta":
				send("delta", 0, map[string]any{"attempt": m.Attempt, "text": m.Text})
				fl.Flush()
			case "end":
				send("end", 0, map[string]any{"attempt": m.Attempt})
			case "saved":
				if !flush() {
					return
				}
			}
		case <-tick.C:
			if a.SessionLive != nil && !a.SessionLive(r) {
				return
			}
			if !flush() {
				return
			}
		}
	}
}

func (a *API) cancelTask(w http.ResponseWriter, r *http.Request) {
	switch err := a.RT.Cancel(context.WithoutCancel(r.Context()), r.PathValue("id")); {
	case errors.Is(err, runtime.ErrNoTask):
		fail(w, 404, err.Error())
	case err != nil:
		fail(w, 409, err.Error())
	default:
		writeJSON(w, 200, map[string]bool{"ok": true})
	}
}

func (a *API) raiseLimit(w http.ResponseWriter, r *http.Request) {
	var in runtime.Limits
	if !decode(w, r, &in) {
		return
	}
	switch err := a.RT.RaiseLimit(context.WithoutCancel(r.Context()), r.PathValue("id"), in); {
	case errors.Is(err, runtime.ErrNoTask):
		fail(w, 404, err.Error())
	case err != nil:
		fail(w, 409, err.Error())
	default:
		writeJSON(w, 200, map[string]bool{"ok": true})
	}
}

func (a *API) getBudgetSettings(w http.ResponseWriter, r *http.Request) {
	l, err := a.RT.DefaultLimits(r.Context())
	if err != nil {
		serverErr(w, err)
		return
	}
	writeJSON(w, 200, l)
}

func (a *API) setBudgetSettings(w http.ResponseWriter, r *http.Request) {
	var in runtime.Limits
	if !decode(w, r, &in) {
		return
	}
	if err := in.Validate(); err != nil {
		fail(w, 400, err.Error())
		return
	}
	// One statement: both limits change together or not at all.
	if _, err := a.db().Exec(r.Context(), `INSERT INTO settings (key, value) VALUES ('task_token_limit',$1), ('task_turn_limit',$2)
		ON CONFLICT (key) DO UPDATE SET value=excluded.value`, strconv.FormatInt(in.Tokens, 10), strconv.Itoa(in.Turns)); err != nil {
		serverErr(w, err)
		return
	}
	writeJSON(w, 200, in)
}

// control wraps a runtime action on a task: unknown task is 404, a refused action is 409.
func (a *API) control(w http.ResponseWriter, r *http.Request, do func(ctx context.Context, id string) error) {
	switch err := do(context.WithoutCancel(r.Context()), r.PathValue("id")); {
	case errors.Is(err, runtime.ErrNoTask):
		fail(w, 404, err.Error())
	case err != nil:
		fail(w, 409, err.Error())
	default:
		writeJSON(w, 200, map[string]bool{"ok": true})
	}
}

func (a *API) retryTask(w http.ResponseWriter, r *http.Request)  { a.control(w, r, a.RT.Retry) }
func (a *API) pauseTask(w http.ResponseWriter, r *http.Request)  { a.control(w, r, a.RT.Pause) }
func (a *API) resumeTask(w http.ResponseWriter, r *http.Request) { a.control(w, r, a.RT.Resume) }

func (a *API) nudgeTask(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Text string `json:"text"`
	}
	if !decode(w, r, &in) {
		return
	}
	a.control(w, r, func(ctx context.Context, id string) error { return a.RT.Nudge(ctx, id, in.Text) })
}

func (a *API) answerQuestion(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	var in struct {
		Answer string `json:"answer"`
	}
	if !ok || !decode(w, r, &in) {
		return
	}
	switch err := a.RT.Answer(context.WithoutCancel(r.Context()), id, in.Answer); {
	case errors.Is(err, runtime.ErrNoQuestion):
		fail(w, 404, err.Error())
	case err != nil:
		fail(w, 409, err.Error())
	default:
		writeJSON(w, 200, map[string]bool{"ok": true})
	}
}
