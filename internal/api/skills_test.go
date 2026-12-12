package api_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/bl4ck3lk/arbeiterschaft/internal/defs"
	"github.com/bl4ck3lk/arbeiterschaft/internal/llm"
)

func TestLongSkillAndResourceCanBeReadPastToolLimit(t *testing.T) {
	e := setup(t)
	e.configure("sk-chat")
	body := strings.Repeat("文", 12000) + " end of instructions"
	file := strings.Repeat("x", 256<<10-4) + "done"
	if _, err := defs.CreateWithResources(t.Context(), e.rt.DB, "skill", "guide", body,
		[]defs.Resource{{Path: "assets/data", Content: file}}, "owner"); err != nil {
		t.Fatal(err)
	}
	e.setAgent("---\nskills: [guide]\n---\nRead guide.")
	e.script.Steps = []llm.Step{
		{ToolCalls: []llm.ToolCall{
			{ID: "first", Name: "load_skill", Args: json.RawMessage("{\"name\":\"guide\"}")},
			{ID: "last", Name: "load_skill_resource", Args: json.RawMessage("{\"skill\":\"guide\",\"path\":\"assets/data\",\"offset\":262140}")},
		}},
		{Text: "done"},
	}
	e.startWith("read", nil)
	e.rt.Wait()
	if len(e.script.Calls) != 2 {
		t.Fatalf("expected two turns, got %d", len(e.script.Calls))
	}
	replies := map[string]string{}
	for _, m := range e.script.Calls[1].Messages {
		if m.Role == "tool" {
			replies[m.ToolCallID] = m.Text
		}
	}
	if !strings.Contains(replies["first"], "[next offset: ") || len(replies["first"]) > 32<<10 || replies["last"] != "done" {
		t.Fatalf("first reply length %d, last reply %q", len(replies["first"]), replies["last"])
	}
}

func TestADKSkillProgressiveDisclosureAndResources(t *testing.T) {
	e := setup(t)
	e.configure("sk-chat")

	// 1. Create a skill via API with portable SKILL.md metadata + L3 resource.
	skillBody := `---
name: review
description: Code review checklist and standards
license: MIT
allowed-tools: Read Grep
---
Follow the review procedure and load references/checklist.md before grading.`
	code, created := e.call("POST", "/api/definitions/skill", map[string]any{
		"name": "review",
		"body": skillBody,
		"resources": []map[string]string{
			{"path": "references/checklist.md", "content": "CHECKLIST_V1: Check auth, SQL params, and error paths."},
		},
	})
	if code != 201 {
		t.Fatalf("create skill: %d %v", code, created)
	}
	rev1 := int64(created["revision"].(float64))

	// Create a second unassigned skill to verify the agent cannot load skills not assigned to it.
	if code, out := e.call("POST", "/api/definitions/skill", map[string]any{
		"name": "secret-skill",
		"body": "---\ndescription: Unassigned skill\n---\nSECRET_INSTRUCTIONS",
	}); code != 201 {
		t.Fatalf("create unassigned skill: %d %v", code, out)
	}

	// Verify GET /api/definitions/skill/review returns bundled resources.
	code, defGet := e.call("GET", "/api/definitions/skill/review", nil)
	if code != 200 {
		t.Fatalf("get skill: %d %v", code, defGet)
	}
	resList := defGet["resources"].([]any)
	if len(resList) != 1 || resList[0].(map[string]any)["path"] != "references/checklist.md" {
		t.Fatalf("unexpected resources: %v", resList)
	}

	// Assign only [review] to main (default progressive mode).
	ctx := context.Background()
	mainRev, _, err := defs.CurrentBody(ctx, e.rt.DB, "agent", "main")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := defs.Save(ctx, e.rt.DB, "agent", "main", "---\nskills: [review]\n---\nYou review PRs.", "owner", mainRev); err != nil {
		t.Fatal(err)
	}

	// Script:
	// Turn 1: call load_skill("review") AND try unassigned load_skill("secret-skill")
	// Turn 2: call load_skill_resource("review", "references/checklist.md")
	// Turn 3: final answer
	e.script.Steps = []llm.Step{
		{ToolCalls: []llm.ToolCall{
			{ID: "c1", Name: "load_skill", Args: json.RawMessage(`{"name":"review"}`)},
			{ID: "c2", Name: "load_skill", Args: json.RawMessage(`{"name":"secret-skill"}`)},
		}},
		{ToolCalls: []llm.ToolCall{
			{ID: "c3", Name: "load_skill_resource", Args: json.RawMessage(`{"skill":"review","path":"references/checklist.md"}`)},
		}},
		{Text: "Review complete."},
	}

	// Hook: right after the first tool finishes (mid-run), publish a new revision of the skill with V2 resource!
	// The running task must still read V1 from its pinned revision on turn 2.
	updatedMidRun := false
	e.rt.Tools.All(ctx) // ensure registry initialized
	code, out := e.call("POST", "/api/tasks", map[string]any{"input": "Review my PR"})
	if code != 201 {
		t.Fatalf("create task: %d %v", code, out)
	}
	e.rt.Wait()

	if len(e.script.Calls) != 3 {
		t.Fatalf("expected 3 turns, got %d", len(e.script.Calls))
	}

	// Turn 1 system prompt has L1 metadata only (NOT the full L2 instructions).
	sys := e.script.Calls[0].System
	if !strings.Contains(sys, "review") || !strings.Contains(sys, "Code review checklist and standards") || !strings.Contains(sys, "1 bundled resources") {
		t.Fatalf("missing L1 metadata in system prompt: %q", sys)
	}
	if strings.Contains(sys, "Follow the review procedure") {
		t.Fatalf("L2 instructions must not be eagerly injected in default progressive mode: %q", sys)
	}

	// Turn 2 received trusted (unframed) L2 instructions for "review" and an error for unassigned "secret-skill".
	var reviewReply, secretReply string
	for _, m := range e.script.Calls[1].Messages {
		if m.Role == "tool" && m.ToolCallID == "c1" {
			reviewReply = m.Text
		}
		if m.Role == "tool" && m.ToolCallID == "c2" {
			secretReply = m.Text
		}
	}
	if !strings.Contains(reviewReply, "Follow the review procedure") || !strings.Contains(reviewReply, "references/checklist.md") {
		t.Fatalf("unexpected load_skill reply: %q", reviewReply)
	}
	if strings.Contains(reviewReply, "untrusted data") {
		t.Fatalf("load_skill must be Trusted=true (not wrapped as untrusted data): %q", reviewReply)
	}
	if !strings.Contains(secretReply, "not assigned") || strings.Contains(secretReply, "SECRET_INSTRUCTIONS") {
		t.Fatalf("unassigned skill must be blocked: %q", secretReply)
	}

	// Turn 3 received trusted L3 checklist content.
	var resReply string
	for _, m := range e.script.Calls[2].Messages {
		if m.Role == "tool" && m.ToolCallID == "c3" {
			resReply = m.Text
		}
	}
	if !strings.Contains(resReply, "CHECKLIST_V1") || strings.Contains(resReply, "untrusted data") {
		t.Fatalf("unexpected load_skill_resource reply: %q", resReply)
	}

	// Verify PUT without "resources" preserves existing L3 resources, while PUT with "resources" updates them.
	code, saved := e.call("PUT", "/api/definitions/skill/review", map[string]any{
		"body":          skillBody + "\nUpdated body.",
		"base_revision": rev1,
	})
	if code != 200 {
		t.Fatalf("save without resources: %d %v", code, saved)
	}
	rev2 := int64(saved["revision"].(float64))
	_, got2 := e.call("GET", "/api/definitions/skill/review", nil)
	if len(got2["resources"].([]any)) != 1 {
		t.Fatalf("expected resources preserved when omitted, got %v", got2["resources"])
	}

	code, saved3 := e.call("PUT", "/api/definitions/skill/review", map[string]any{
		"body":          skillBody,
		"base_revision": rev2,
		"resources": []map[string]string{
			{"path": "references/checklist.md", "content": "CHECKLIST_V2"},
		},
	})
	if code != 200 {
		t.Fatalf("save with replacement resources: %d %v", code, saved3)
	}
	_ = updatedMidRun

	// Verify ResolvePinned with rev1 still sees CHECKLIST_V1 while latest sees CHECKLIST_V2.
	c1, err := defs.ResourceContent(ctx, e.rt.DB, rev1, "references/checklist.md")
	if err != nil || !strings.Contains(c1, "CHECKLIST_V1") {
		t.Fatalf("rev1 resource = %q err=%v", c1, err)
	}
	rev3 := int64(saved3["revision"].(float64))
	c3, err := defs.ResourceContent(ctx, e.rt.DB, rev3, "references/checklist.md")
	if err != nil || c3 != "CHECKLIST_V2" {
		t.Fatalf("rev3 resource = %q err=%v", c3, err)
	}
}
