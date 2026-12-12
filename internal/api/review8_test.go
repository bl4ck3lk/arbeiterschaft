package api_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bl4ck3lk/arbeiterschaft/internal/llm"
)

// Argument names are read exactly as the approval rules read them. "Agent" is not "agent".
func TestDelegateRefusesArgumentNamesThatPolicyWouldNotSee(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.agent("bravo", "You are bravo.")
	e.setAgent("---\ndelegates: [bravo]\n---\nmain")
	args, _ := json.Marshal(map[string]string{"Agent": "bravo", "Input": "x"})
	e.script.Steps = []llm.Step{{ToolCalls: []llm.ToolCall{{ID: "d1", Name: "delegate", Args: args}}}, {Text: "done"}}
	id := e.startWith("go", nil)
	e.rt.Wait()
	if len(e.runs(id)) != 1 {
		t.Fatalf("a delegate ran: %+v", e.runs(id))
	}
	if m := e.script.Calls[1].Messages; !strings.Contains(m[len(m)-1].Text, "does not take an argument") {
		t.Fatalf("the caller was not told: %s", m[len(m)-1].Text)
	}
}

// A rule can ask for approval of the built-in delegation tool, and the model is not told delegation is down.
func TestRuleForDelegateIsAccepted(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.agent("bravo", "You are bravo.")
	e.setAgent("---\ndelegates: [bravo]\nrules:\n  - {tool: delegate, decision: ask}\n---\nmain")
	e.script.Steps = []llm.Step{del("bravo", "x"), {Text: "never"}}
	id := e.startWith("go", nil)
	e.invocation(id, "pending")
	if sys := e.script.Calls[0].System; strings.Contains(sys, "unavailable") {
		t.Fatalf("delegation was reported as unavailable: %s", sys)
	}
	e.call("POST", "/api/tasks/"+id+"/cancel", nil)
	e.rt.Wait()
}

// The model is told the result schema it must satisfy.
func TestResultSchemaReachesTheModel(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.setAgent("---\nresult_schema:\n  type: object\n  required: [score]\n  properties:\n    score: {type: integer}\n---\nReturn JSON.")
	e.script.Steps = []llm.Step{{Text: `{"score": 1}`}}
	id := e.startWith("go", nil)
	e.rt.Wait()
	if sys := e.script.Calls[0].System; !strings.Contains(sys, "JSON Schema") || !strings.Contains(sys, `"score"`) {
		t.Fatalf("system prompt: %s", sys)
	}
	if status(e.task(id)) != "completed" {
		t.Fatalf("status %s", status(e.task(id)))
	}
}

// When the root run fails, the task fails even if it was Budget exhausted, and outstanding follow-ups are stopped.
func TestRootFailureStopsOutstandingFollowUps(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.script.Steps = []llm.Step{{Err: &llm.Error{Kind: "auth", Msg: "bad key"}, Delay: 400 * time.Millisecond}}
	id := e.startWith("go", nil)
	time.Sleep(150 * time.Millisecond)
	ctx := context.Background()
	e.rt.DB.Exec(ctx, `UPDATE tasks SET status='budget_exhausted' WHERE id=$1`, id)
	if _, err := e.rt.DB.Exec(ctx, `INSERT INTO runs (task_id, agent, kind, status, depth, input) VALUES ($1,'main','followup','deferred',1,'x')`, id); err != nil {
		t.Fatal(err)
	}
	e.rt.Wait()
	var tstatus, fstatus string
	e.rt.DB.QueryRow(ctx, `SELECT t.status, (SELECT status FROM runs WHERE task_id=t.id AND kind='followup') FROM tasks t WHERE t.id=$1`, id).Scan(&tstatus, &fstatus)
	if tstatus != "failed" || fstatus != "cancelled" {
		t.Fatalf("task=%s followup=%s", tstatus, fstatus)
	}
}

// An event whose transaction commits after a later event's is still delivered to an open stream.
func TestStreamDeliversAnEventThatCommitsLate(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.script.Steps = []llm.Step{{Text: "hi"}}
	id := e.startWith("go", nil)
	e.rt.Wait()
	ctx := context.Background()
	slow, err := e.rt.DB.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer slow.Rollback(ctx)
	if _, err := slow.Exec(ctx, `INSERT INTO task_events (task_id, type, payload) VALUES ($1,'probe','{"n":"late"}')`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.rt.DB.Exec(ctx, `INSERT INTO task_events (task_id, type, payload) VALUES ($1,'probe','{"n":"early"}')`, id); err != nil {
		t.Fatal(err)
	}
	resp, err := http.Get(e.srv.URL + "/api/tasks/" + id + "/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	seen := make(chan string, 100)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			if l := sc.Text(); strings.Contains(l, `"n":"`) {
				seen <- l
			}
		}
	}()
	wait := func(want string) {
		t.Helper()
		deadline := time.After(8 * time.Second)
		for {
			select {
			case l := <-seen:
				if strings.Contains(l, want) {
					return
				}
			case <-deadline:
				t.Fatalf("the stream never delivered %q", want)
			}
		}
	}
	wait("early")
	if err := slow.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	wait("late")
}
