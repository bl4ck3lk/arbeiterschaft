package api_test

import (
	"context"
	"testing"

	"github.com/bl4ck3lk/arbeiterschaft/internal/llm"
)

// A task paused after its last run finished has no run left to settle it. Resume must do that.
func TestResumeSettlesATaskWhoseRunFinishedWhilePaused(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.script.Steps = []llm.Step{{Text: "done"}}
	id := e.startWith("go", nil)
	e.rt.Wait()
	ctx := context.Background()
	// Put the task in the state a pause leaves when it races the final save.
	if _, err := e.rt.DB.Exec(ctx, `UPDATE tasks SET status='paused' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if code, _ := e.call("POST", "/api/tasks/"+id+"/resume", nil); code != 200 {
		t.Fatalf("resume: %d", code)
	}
	if got := status(e.task(id)); got != "completed" {
		t.Fatalf("a resumed task with nothing left to run must complete, got %s", got)
	}
}
