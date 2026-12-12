package api_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/bl4ck3lk/arbeiterschaft/internal/llm"
)

func (e *env) selectTestModel(model string) string {
	var id int64
	if err := e.rt.DB.QueryRow(context.Background(), `SELECT id FROM connections ORDER BY id LIMIT 1`).Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	code, out := e.call("POST", "/api/model-selection", map[string]any{"connection_id": id, "model": model})
	if code != 200 {
		e.t.Fatalf("select: %d %v", code, out)
	}
	return out["profile"].(string)
}

func TestTaskModelOverridesAndIsolation(t *testing.T) {
	e := setup(t)
	e.configure("")
	selected := e.selectTestModel("m-2")
	if again := e.selectTestModel("m-2"); again != selected {
		t.Fatal("selection duplicated profile")
	}
	if old := e.selectTestModel("m-1"); old != "fast" {
		t.Fatal("existing profile not reused")
	}
	e.script.Steps = []llm.Step{{Text: "done"}}
	code, out := e.call("POST", "/api/tasks", map[string]any{"input": "one", "model_profile": selected})
	if code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	id := out["id"].(string)
	e.rt.Wait()
	if e.script.Calls[0].Model != "m-2" {
		t.Fatal("task model ignored")
	}
	if e.task(id)["task"].(map[string]any)["model_profile"] != selected {
		t.Fatal("task choice not persisted")
	}
	choice, err := e.rt.ChooseRunProfile(context.Background(), id, "delegate", "helper", "")
	if err != nil || choice.Name != "fast" {
		t.Fatalf("task choice leaked to delegate: %+v %v", choice, err)
	}
	choice, err = e.rt.ChooseProfile(context.Background(), "main", "")
	if err != nil || choice.Name != "fast" {
		t.Fatal("default changed")
	}
	code, _ = e.call("PUT", "/api/tasks/"+id+"/model", map[string]any{"profile": "missing"})
	if code != 400 {
		t.Fatalf("invalid model accepted: %d", code)
	}
	code, _ = e.call("PUT", "/api/tasks/"+id+"/model", map[string]any{"profile": ""})
	if code != 200 {
		t.Fatal("clear failed")
	}
	choice, err = e.rt.ChooseRunProfile(context.Background(), id, "root", "main", "")
	if err != nil || choice.Name != "fast" {
		t.Fatal("clear did not restore inheritance")
	}
}

func TestTaskModelChangeAtNextCall(t *testing.T) {
	e := setup(t)
	e.configure("")
	selected := e.selectTestModel("m-2")
	e.script.Steps = []llm.Step{ask("Continue?"), {Text: "done"}}
	id := e.startWith("hello", nil)
	q := e.pendingQuestion(id)
	code, out := e.call("PUT", "/api/tasks/"+id+"/model", map[string]any{"profile": selected})
	if code != 200 {
		t.Fatalf("change: %d %v", code, out)
	}
	e.call("POST", fmt.Sprintf("/api/questions/%d/answer", q), map[string]any{"answer": "yes"})
	e.rt.Wait()
	if len(e.script.Calls) != 2 || e.script.Calls[0].Model != "m-1" || e.script.Calls[1].Model != "m-2" {
		t.Fatal("model did not change between calls")
	}
	attempts := e.task(id)["attempts"].([]any)
	if attempts[0].(map[string]any)["model"] != "m-1" || attempts[1].(map[string]any)["model"] != "m-2" {
		t.Fatal("attempt history does not report actual models")
	}
}

func TestTaskModelWorksWithoutAppDefault(t *testing.T) {
	e := setup(t)
	e.configure("")
	selected := e.selectTestModel("m-2")
	e.call("PUT", "/api/settings/default-profile", map[string]any{"profile": ""})
	e.script.Steps = []llm.Step{{Text: "done"}}
	code, out := e.call("POST", "/api/tasks", map[string]any{"input": "one", "model_profile": selected})
	if code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	e.rt.Wait()
	if e.script.Calls[0].Model != "m-2" {
		t.Fatal("explicit task model ignored")
	}
}
