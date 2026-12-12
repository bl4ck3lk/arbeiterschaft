package api_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/bl4ck3lk/arbeiterschaft/internal/llm"
)

// A provider error with NUL and a cut multibyte character still fails the task cleanly.
func TestFailureTextWithNULAndBrokenUTF8IsSaved(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.script.Steps = []llm.Step{{Err: &llm.Error{Kind: "auth", Msg: "bad\x00key \xc3"}}}
	id := e.startWith("go", nil)
	e.waitStatus(id, "failed")
	e.rt.Wait()
}

// ask_owner reads its exact key. A differently cased key creates no question.
func TestAskOwnerRejectsAnAliasedKey(t *testing.T) {
	e := setup(t)
	e.configure("")
	args, _ := json.Marshal(map[string]string{"Question": "x?"})
	e.script.Steps = []llm.Step{{ToolCalls: []llm.ToolCall{{ID: "a", Name: "ask_owner", Args: args}}}, {Text: "ok"}}
	id := e.startWith("go", nil)
	e.waitStatus(id, "completed")
	e.rt.Wait()
	var n int
	e.rt.DB.QueryRow(context.Background(), `SELECT count(*) FROM questions WHERE task_id=$1`, id).Scan(&n)
	if n != 0 {
		t.Fatalf("%d questions from an aliased key", n)
	}
}

// Resume with an unanswered question shows Needs input again.
func TestResumeKeepsNeedsInputWhileAQuestionIsPending(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.script.Steps = []llm.Step{ask("anyone?"), {Text: "done"}}
	id := e.startWith("go", nil)
	e.pendingQuestion(id)
	if code, _ := e.call("POST", "/api/tasks/"+id+"/pause", nil); code != 200 {
		t.Fatal("pause")
	}
	if code, _ := e.call("POST", "/api/tasks/"+id+"/resume", nil); code != 200 {
		t.Fatal("resume")
	}
	time.Sleep(200 * time.Millisecond)
	if s := status(e.task(id)); s != "needs_input" {
		t.Fatalf("task is %s", s)
	}
	e.rt.Cancel(context.Background(), id)
	e.rt.Wait()
}
