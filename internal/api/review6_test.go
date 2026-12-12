package api_test

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"encoding/json"
	"github.com/bl4ck3lk/arbeiterschaft/internal/llm"
	"github.com/bl4ck3lk/arbeiterschaft/internal/policy"
	"github.com/bl4ck3lk/arbeiterschaft/internal/tools"
)

func newTool(name, out string) *tools.Tool {
	return &tools.Tool{Identity: name, Description: "d", Default: policy.Allow, Schema: json.RawMessage(`{"type":"object"}`),
		Call: func(context.Context, json.RawMessage) (string, bool, error) { return out, false, nil }}
}

// The approval card gets the argument text exactly, so a large integer is not shown rounded.
func TestApprovalShowsLargeIntegersExactly(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.withTool(policy.Allow)
	e.setAgent("---\ntools: [rec]\nrules:\n  - {tool: rec, decision: ask}\n---\nUse tools.")
	e.script.Steps = []llm.Step{toolStep("rec", `{"record_id":9007199254740993}`), {Text: "done"}}
	id := e.start("go")
	e.invocation(id, "pending")
	_, task := e.call("GET", "/api/tasks/"+id, nil)
	inv := task["invocations"].([]any)[0].(map[string]any)
	if text, _ := inv["args_text"].(string); !strings.Contains(text, "9007199254740993") {
		t.Fatalf("args_text = %q", text)
	}
}

// Tool output cut at 32 KiB stays valid UTF-8, so it saves and the invocation finishes.
func TestLongMultibyteToolOutputIsSaved(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.rt.Tools.Register(newTool("wide", strings.Repeat("界", 11000)+"\x00"))
	e.setAgent("---\ntools: [wide]\nrules:\n  - {tool: wide, decision: allow}\n---\nUse tools.")
	e.script.Steps = []llm.Step{toolStep("wide", `{}`), {Text: "done"}}
	id := e.start("go")
	e.rt.Wait()
	var st string
	var res *string
	e.rt.DB.QueryRow(context.Background(), `SELECT status, result FROM tool_invocations WHERE task_id=$1`, id).Scan(&st, &res)
	if st != "succeeded" || res == nil || !utf8.ValidString(*res) || strings.Contains(*res, "\x00") {
		t.Fatalf("status=%s result valid=%v", st, res != nil && utf8.ValidString(*res))
	}
}

// Tokens reported by finished turns stay on the attempt when a later turn fails.
func TestUsageSurvivesALaterFailure(t *testing.T) {
	e := setup(t)
	e.configure("")
	e.withTool(policy.Allow)
	e.setAgent("---\ntools: [rec]\nrules:\n  - {tool: rec, decision: allow}\n---\nUse tools.")
	step := toolStep("rec", `{}`)
	step.Usage = &llm.Usage{Input: 100, Output: 20}
	e.script.Steps = []llm.Step{step, {Err: &llm.Error{Kind: "auth", Msg: "bad key"}}}
	id := e.start("go")
	e.rt.Wait()
	var in, out *int
	e.rt.DB.QueryRow(context.Background(), `SELECT a.input_tokens, a.output_tokens FROM attempts a JOIN runs r ON r.id=a.run_id WHERE r.task_id=$1`, id).Scan(&in, &out)
	if in == nil || *in != 100 || out == nil || *out != 20 {
		t.Fatalf("tokens lost: %v %v", in, out)
	}
}
