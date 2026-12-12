package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bl4ck3lk/arbeiterschaft/internal/defs"
	"github.com/bl4ck3lk/arbeiterschaft/internal/llm"
	"github.com/bl4ck3lk/arbeiterschaft/internal/runtime"
)

func (e *env) configureDecision(name, model string) {
	code, c := e.call("POST", "/api/connections", map[string]any{
		"name":       name + "-conn",
		"api_format": "systemone",
		"base_url":   "https://openrouter.ai/api",
		"key":        "or-secret",
	})
	if code != 201 {
		e.t.Fatalf("decision connection: %d %v", code, c)
	}
	code, out := e.call("POST", "/api/profiles", map[string]any{
		"name":          name,
		"connection_id": c["id"],
		"model":         model,
	})
	if code != 200 {
		e.t.Fatalf("decision profile: %d %v", code, out)
	}
	code, out = e.call("PUT", "/api/settings/default-decision-profile", map[string]any{"profile": name})
	if code != 200 {
		e.t.Fatalf("default decision profile: %d %v", code, out)
	}
}

func TestProviderSetupSystemOneSavesDecisionDefaultOnly(t *testing.T) {
	e := setup(t)
	e.configure("sk-chat") // sets default_profile = "fast"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/systemone" {
			t.Errorf("unexpected path: %s", r.URL.Path)
			w.WriteHeader(404)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"model":"typesafe/jev-1.14","answers":{"ok":{"type":"noul","noul":0.99}},"usage":{"input_tokens":8,"output_tokens":0}}`))
	}))
	defer srv.Close()

	// Use the real systemone adapter against the mock server.
	e.rt.NewClient = func(p runtime.Profile) (llm.Client, error) {
		return llm.New(llm.Config{Format: p.Format, BaseURL: p.BaseURL, Key: p.Key, HTTP: srv.Client()})
	}

	code, out := e.call("POST", "/api/provider-setup", map[string]any{
		"action":     "save",
		"name":       "OpenRouter Decisions",
		"api_format": "systemone",
		"base_url":   srv.URL,
		"key":        "or-key",
		"model":      "typesafe/jev-1.14",
	})
	if code != 201 || out["ok"] != true {
		t.Fatalf("provider-setup systemone: %d %v", code, out)
	}

	_, s := e.call("GET", "/api/settings", nil)
	if s["default_profile"] != "fast" {
		t.Fatalf("default_profile clobbered: %v", s["default_profile"])
	}
	if s["default_decision_profile"] != "OpenRouter Decisions" {
		t.Fatalf("default_decision_profile = %v", s["default_decision_profile"])
	}

	// System One profile cannot be set as default chat profile, and chat profile cannot be default decision profile.
	if code, _ := e.call("PUT", "/api/settings/default-profile", map[string]any{"profile": "OpenRouter Decisions"}); code != 400 {
		t.Fatalf("expected 400 setting systemone as default chat profile, got %d", code)
	}
	if code, _ := e.call("PUT", "/api/settings/default-decision-profile", map[string]any{"profile": "fast"}); code != 400 {
		t.Fatalf("expected 400 setting non-systemone as default decision profile, got %d", code)
	}
}

func TestAdHocDecisionTaskSinglePassAndRejectsNudge(t *testing.T) {
	e := setup(t)
	e.configure("sk-chat")

	// Without a decision model, ad-hoc decision tasks must fail explicitly (no silent LLM fallback).
	questions := map[string]any{
		"tier": map[string]any{
			"type":         "choice",
			"instructions": "Pick a tier",
			"criteria":     map[string]string{"billing": "payments", "technical": "bugs"},
		},
		"urgent": map[string]any{
			"type":         "noul",
			"instructions": "Is this urgent?",
		},
	}
	code, out := e.call("POST", "/api/tasks", map[string]any{"input": "my payouts failed", "questions": questions})
	if code != 409 || !strings.Contains(out["error"].(string), "Settings") {
		t.Fatalf("expected explicit 409 when no decision model configured: %d %v", code, out)
	}

	// Explicitly passing a non-systemone profile must also be rejected.
	code, out = e.call("POST", "/api/tasks", map[string]any{"input": "my payouts failed", "questions": questions, "model_profile": "fast"})
	if code != 409 || !strings.Contains(out["error"].(string), "System One") {
		t.Fatalf("expected explicit 409 for non-systemone profile: %d %v", code, out)
	}

	// Configure a System One decision profile and run the ad-hoc decision task.
	e.configureDecision("jev", "typesafe/jev-1.14")
	e.script.Steps = []llm.Step{{
		Text:  `{"answers":{"tier":{"type":"choice","choice":"billing","confidence":0.97},"urgent":{"type":"noul","noul":0.91}}}`,
		Usage: &llm.Usage{Input: 45, Output: 0},
	}}

	code, out = e.call("POST", "/api/tasks", map[string]any{"input": "my payouts failed", "questions": questions})
	if code != 201 {
		t.Fatalf("create decision task: %d %v", code, out)
	}
	id := out["id"].(string)
	e.rt.Wait()

	if len(e.script.Calls) != 1 {
		t.Fatalf("expected 1 single-pass call, got %d", len(e.script.Calls))
	}
	if len(e.script.Calls[0].Questions) != 2 || len(e.script.Calls[0].Tools) != 0 || !e.script.Calls[0].NoTools {
		t.Fatalf("unexpected request: questions=%d tools=%d noTools=%v", len(e.script.Calls[0].Questions), len(e.script.Calls[0].Tools), e.script.Calls[0].NoTools)
	}

	_, got := e.call("GET", "/api/tasks/"+id, nil)
	task := got["task"].(map[string]any)
	if task["status"] != "completed" || task["is_decision"] != true || task["agent"] != "decision" {
		t.Fatalf("unexpected task detail: %v", task)
	}

	// Nudge is rejected on decision tasks.
	code, out = e.call("POST", "/api/tasks/"+id+"/nudge", map[string]any{"text": "try again"})
	if code != 409 || !strings.Contains(out["error"].(string), "single-pass") {
		t.Fatalf("expected 409 on nudge for decision task, got %d %v", code, out)
	}

	// Changing task model to a chat model must be rejected.
	if code, _ := e.call("PUT", "/api/tasks/"+id+"/model", map[string]any{"profile": "fast"}); code != 400 {
		t.Fatalf("expected 400 assigning chat model to decision task, got %d", code)
	}
}

func TestTaskKeepsModeAfterAgentEdit(t *testing.T) {
	const chat = "Answer the request."
	const decision = "---\nquestions:\n  urgent: {type: noul, instructions: 'Is it urgent?'}\n---\n"
	for _, tc := range []struct {
		before, after, good, bad string
		isDecision               bool
		nudge                    int
	}{
		{decision, chat, "jev", "fast", true, 409},
		{chat, decision, "fast", "jev", false, 200},
	} {
		t.Run(tc.good, func(t *testing.T) {
			e := setup(t)
			e.configure("sk-chat")
			e.configureDecision("jev", "typesafe/jev-1.14")
			e.setAgent(tc.before)
			e.script.Steps = []llm.Step{
				{Err: &llm.Error{Kind: "auth", Msg: "bad key"}},
				{Text: "{\"answers\":{\"urgent\":{\"type\":\"noul\",\"noul\":0.8}}}"},
				{Text: "follow-up"},
			}
			url := "/api/tasks/" + e.startWith("check", nil)
			e.rt.Wait()
			e.setAgent(tc.after)
			_, got := e.call("GET", url, nil)
			task := got["task"].(map[string]any)
			if task["is_decision"] != tc.isDecision || (task["questions"] != nil) != tc.isDecision {
				t.Errorf("task changed mode after edit: %v", task)
			}
			for profile, want := range map[string]int{tc.bad: 400, tc.good: 200} {
				if code, out := e.call("PUT", url+"/model", map[string]any{"profile": profile}); code != want {
					t.Errorf("model %s: %d %v", profile, code, out)
				}
			}
			if code, out := e.call("POST", url+"/retry", nil); code != 200 {
				t.Fatalf("retry: %d %v", code, out)
			}
			e.rt.Wait()
			_, got = e.call("GET", url, nil)
			if status(got) != "completed" || len(e.script.Calls) != 2 || (len(e.script.Calls[1].Questions) > 0) != tc.isDecision {
				t.Errorf("retry changed mode or failed: %v", got["task"])
			}
			if code, out := e.call("POST", url+"/nudge", map[string]string{"text": "follow up"}); code != tc.nudge {
				t.Errorf("nudge: %d %v", code, out)
			}
			e.rt.Wait()
		})
	}
}

func TestSavedDecisionAgentWithTrigger(t *testing.T) {
	e := setup(t)
	e.configure("sk-chat")
	e.configureDecision("jev", "typesafe/jev-1.14")

	ctx := context.Background()
	if _, err := defs.Create(ctx, e.rt.DB, "agent", "handler", "---\ndescription: handles routed tickets\n---\nHandle the routed ticket.", "owner"); err != nil {
		t.Fatal(err)
	}
	routerBody := `---
description: Routes incoming tickets
triggers:
  - on: run.completed
    agent: handler
questions:
  team:
    type: choice
    instructions: Pick team
    criteria:
      billing: Payments
      support: General
---
`
	if _, err := defs.Create(ctx, e.rt.DB, "agent", "router", routerBody, "owner"); err != nil {
		t.Fatal(err)
	}

	// Step 1: router decision run; Step 2: triggered handler LLM run.
	e.script.Steps = []llm.Step{
		{Text: `{"answers":{"team":{"type":"choice","choice":"billing","confidence":0.99}}}`, Usage: &llm.Usage{Input: 20, Output: 0}},
		{Text: "Routed to billing team.", Usage: &llm.Usage{Input: 50, Output: 10}},
	}

	code, out := e.call("POST", "/api/tasks", map[string]any{"input": "double charged", "agent": "router"})
	if code != 201 {
		t.Fatalf("create router task: %d %v", code, out)
	}
	id := out["id"].(string)
	e.rt.Wait()

	_, got := e.call("GET", "/api/tasks/"+id, nil)
	task := got["task"].(map[string]any)
	if task["status"] != "completed" || task["is_decision"] != true || task["agent"] != "router" {
		t.Fatalf("unexpected task: %v", task)
	}
	runs := got["runs"].([]any)
	if len(runs) != 2 {
		t.Fatalf("expected 2 runs (root decision + triggered followup), got %d: %v", len(runs), runs)
	}
	if len(e.script.Calls) != 2 {
		t.Fatalf("expected 2 model calls, got %d", len(e.script.Calls))
	}
	if len(e.script.Calls[0].Questions) != 1 || len(e.script.Calls[1].Questions) != 0 {
		t.Fatalf("unexpected call shapes: call0=%d call1=%d", len(e.script.Calls[0].Questions), len(e.script.Calls[1].Questions))
	}
}

func TestDecisionDelegateSuccessFailAndSkip(t *testing.T) {
	ctx := context.Background()

	t.Run("delegate succeeds with systemone configured", func(t *testing.T) {
		e := setup(t)
		e.configure("sk-chat")
		e.configureDecision("jev", "typesafe/jev-1.14")

		routerBody := "---\ndescription: classify\nquestions:\n  urgent:\n    type: noul\n    instructions: Is it urgent?\n---\n"
		if _, err := defs.Create(ctx, e.rt.DB, "agent", "router", routerBody, "owner"); err != nil {
			t.Fatal(err)
		}
		rev, _, _ := defs.CurrentBody(ctx, e.rt.DB, "agent", "main")
		if _, err := defs.Save(ctx, e.rt.DB, "agent", "main", "---\ndelegates: [router]\n---\nDelegate to router.", "owner", rev); err != nil {
			t.Fatal(err)
		}

		e.script.Steps = []llm.Step{
			{ToolCalls: []llm.ToolCall{{ID: "c1", Name: "delegate", Args: json.RawMessage(`{"agent":"router","input":"server is down"}`)}}},
			{Text: `{"answers":{"urgent":{"type":"noul","noul":0.98}}}`, Usage: &llm.Usage{Input: 15, Output: 0}},
			{Text: "Marked urgent."},
		}
		code, out := e.call("POST", "/api/tasks", map[string]any{"input": "check incident"})
		if code != 201 {
			t.Fatalf("%d %v", code, out)
		}
		e.rt.Wait()
		_, got := e.call("GET", "/api/tasks/"+out["id"].(string), nil)
		if got["task"].(map[string]any)["status"] != "completed" {
			t.Fatalf("task not completed: %v", got["task"])
		}
		// Parent saw the decision JSON from the delegate tool.
		lastCall := e.script.Calls[len(e.script.Calls)-1]
		foundToolReply := false
		for _, m := range lastCall.Messages {
			if m.Role == "tool" && strings.Contains(m.Text, `"noul":0.98`) {
				foundToolReply = true
			}
		}
		if !foundToolReply {
			t.Fatalf("parent did not receive decision result: %+v", lastCall.Messages)
		}
	})

	t.Run("delegate fails explicitly when no systemone configured", func(t *testing.T) {
		e := setup(t)
		e.configure("sk-chat")

		routerBody := "---\ndescription: classify\nquestions:\n  urgent:\n    type: noul\n    instructions: Is it urgent?\n---\n"
		if _, err := defs.Create(ctx, e.rt.DB, "agent", "router", routerBody, "owner"); err != nil {
			t.Fatal(err)
		}
		rev, _, _ := defs.CurrentBody(ctx, e.rt.DB, "agent", "main")
		if _, err := defs.Save(ctx, e.rt.DB, "agent", "main", "---\ndelegates: [router]\n---\nDelegate to router.", "owner", rev); err != nil {
			t.Fatal(err)
		}

		e.script.Steps = []llm.Step{
			{ToolCalls: []llm.ToolCall{{ID: "c1", Name: "delegate", Args: json.RawMessage(`{"agent":"router","input":"server is down"}`)}}},
			{Text: "Reported missing decision model."},
		}
		code, out := e.call("POST", "/api/tasks", map[string]any{"input": "check incident"})
		if code != 201 {
			t.Fatalf("%d %v", code, out)
		}
		e.rt.Wait()
		_, got := e.call("GET", "/api/tasks/"+out["id"].(string), nil)
		runs := got["runs"].([]any)
		var delRun map[string]any
		for _, r := range runs {
			rm := r.(map[string]any)
			if rm["kind"] == "delegate" {
				delRun = rm
			}
		}
		if delRun == nil || delRun["status"] != "failed" || !strings.Contains(delRun["error"].(string), "Settings") {
			t.Fatalf("expected failed delegate run with Settings error, got %v", delRun)
		}
	})

	t.Run("delegate skips cleanly when on_missing_decision_model is skip", func(t *testing.T) {
		e := setup(t)
		e.configure("sk-chat")

		routerBody := "---\ndescription: optional classifier\non_missing_decision_model: skip\nquestions:\n  urgent:\n    type: noul\n    instructions: Is it urgent?\n---\n"
		if _, err := defs.Create(ctx, e.rt.DB, "agent", "router", routerBody, "owner"); err != nil {
			t.Fatal(err)
		}
		rev, _, _ := defs.CurrentBody(ctx, e.rt.DB, "agent", "main")
		if _, err := defs.Save(ctx, e.rt.DB, "agent", "main", "---\ndelegates: [router]\n---\nDelegate to router.", "owner", rev); err != nil {
			t.Fatal(err)
		}

		e.script.Steps = []llm.Step{
			{ToolCalls: []llm.ToolCall{{ID: "c1", Name: "delegate", Args: json.RawMessage(`{"agent":"router","input":"server is down"}`)}}},
			{Text: "Proceeded without helper decision."},
		}
		code, out := e.call("POST", "/api/tasks", map[string]any{"input": "check incident"})
		if code != 201 {
			t.Fatalf("%d %v", code, out)
		}
		e.rt.Wait()
		_, got := e.call("GET", "/api/tasks/"+out["id"].(string), nil)
		runs := got["runs"].([]any)
		var delRun map[string]any
		for _, r := range runs {
			rm := r.(map[string]any)
			if rm["kind"] == "delegate" {
				delRun = rm
			}
		}
		if delRun == nil || delRun["status"] != "completed" {
			t.Fatalf("expected skipped delegate run to complete cleanly, got %v", delRun)
		}
		lastCall := e.script.Calls[len(e.script.Calls)-1]
		foundSkipped := false
		for _, m := range lastCall.Messages {
			if m.Role == "tool" && strings.Contains(m.Text, `"skipped":true`) {
				foundSkipped = true
			}
		}
		if !foundSkipped {
			t.Fatalf("expected parent to receive skipped JSON, got %+v", lastCall.Messages)
		}
	})
}

func TestSingleOpenRouterConnectionSharedAcrossChatAndDecisions(t *testing.T) {
	e := setup(t)

	var chatAuths, decAuths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/chat/completions":
			chatAuths = append(chatAuths, r.Header.Get("Authorization"))
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			w.Header().Set("Content-Type", "text/event-stream")
			// If connection_test tool is offered, emit the tool call; otherwise reply with text.
			if _, hasTools := body["tools"]; hasTools && strings.Contains(mustJSON(body["tools"]), "connection_test") {
				w.Write([]byte("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"type\":\"function\",\"function\":{\"name\":\"connection_test\",\"arguments\":\"{\\\"ok\\\":true}\"}}]},\"finish_reason\":\"tool_calls\"}],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":5}}\n\ndata: [DONE]\n\n"))
				return
			}
			w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"chat reply\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":12,\"completion_tokens\":4}}\n\ndata: [DONE]\n\n"))
		case "/v1/systemone":
			decAuths = append(decAuths, r.Header.Get("Authorization"))
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"model":"typesafe/jev-1.14","answers":{"ok":{"type":"noul","noul":0.95}},"usage":{"input_tokens":14,"output_tokens":0}}`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	e.rt.NewClient = func(p runtime.Profile) (llm.Client, error) {
		return llm.New(llm.Config{Format: p.Format, BaseURL: p.BaseURL, Key: p.Key, HTTP: srv.Client()})
	}

	// 1. Create ONE OpenRouter-style openai connection with one API key.
	code, conn := e.call("POST", "/api/connections", map[string]any{
		"name":       "OpenRouter",
		"api_format": "openai",
		"base_url":   srv.URL,
		"key":        "or-key-1",
	})
	if code != 201 {
		t.Fatalf("create connection: %d %v", code, conn)
	}
	connID := conn["id"]

	// 2. Select BOTH a chat model and a Jev decision model on the SAME connection_id.
	code, chatSel := e.call("POST", "/api/model-selection", map[string]any{
		"connection_id": connID,
		"model":         "openai/gpt-4.1",
		"mode":          "chat",
	})
	if code != 200 {
		t.Fatalf("select chat model: %d %v", code, chatSel)
	}
	chatProf := chatSel["profile"].(string)

	code, decSel := e.call("POST", "/api/model-selection", map[string]any{
		"connection_id": connID,
		"model":         "typesafe/jev-1.14",
		"mode":          "decision",
	})
	if code != 200 {
		t.Fatalf("select decision model: %d %v", code, decSel)
	}
	decProf := decSel["profile"].(string)

	if code, out := e.call("PUT", "/api/settings/default-profile", map[string]any{"profile": chatProf}); code != 200 {
		t.Fatalf("set default chat profile: %d %v", code, out)
	}
	if code, out := e.call("PUT", "/api/settings/default-decision-profile", map[string]any{"profile": decProf}); code != 200 {
		t.Fatalf("set default decision profile: %d %v", code, out)
	}

	// Verify both profiles test cleanly against their respective endpoints on the same connection.
	var chatProfID, decProfID int64
	e.rt.DB.QueryRow(context.Background(), `SELECT id FROM profiles WHERE name=$1`, chatProf).Scan(&chatProfID)
	e.rt.DB.QueryRow(context.Background(), `SELECT id FROM profiles WHERE name=$1`, decProf).Scan(&decProfID)
	if code, out := e.call("POST", "/api/profiles/"+itoa(chatProfID)+"/test", nil); code != 200 || out["ok"] != true {
		t.Fatalf("test chat profile: %d %v", code, out)
	}
	if code, out := e.call("POST", "/api/profiles/"+itoa(decProfID)+"/test", nil); code != 200 || out["ok"] != true {
		t.Fatalf("test decision profile: %d %v", code, out)
	}

	// 3. Run a standard chat task -> hits /v1/chat/completions with or-key-1.
	code, out := e.call("POST", "/api/tasks", map[string]any{"input": "say hi"})
	if code != 201 {
		t.Fatalf("create chat task: %d %v", code, out)
	}
	e.rt.Wait()
	_, got := e.call("GET", "/api/tasks/"+out["id"].(string), nil)
	if got["task"].(map[string]any)["status"] != "completed" {
		t.Fatalf("chat task failed: %v", got["task"])
	}

	// 4. Run an ad-hoc decision task -> hits /v1/systemone with or-key-1.
	qs := map[string]any{"ok": map[string]any{"type": "noul", "instructions": "Looks good?"}}
	code, out = e.call("POST", "/api/tasks", map[string]any{"input": "state 1", "questions": qs})
	if code != 201 {
		t.Fatalf("create decision task: %d %v", code, out)
	}
	e.rt.Wait()
	_, got = e.call("GET", "/api/tasks/"+out["id"].(string), nil)
	if got["task"].(map[string]any)["status"] != "completed" {
		t.Fatalf("decision task failed: %v", got["task"])
	}

	// 5. Rotate the key ONCE on the single connection and confirm /v1/systemone gets the new key.
	if code, out := e.call("PUT", "/api/connections/"+itoa(int64(connID.(float64))), map[string]any{
		"name":     "OpenRouter",
		"base_url": srv.URL,
		"key":      "or-key-2",
	}); code != 200 {
		t.Fatalf("rotate key: %d %v", code, out)
	}
	code, out = e.call("POST", "/api/tasks", map[string]any{"input": "state 2", "questions": qs})
	if code != 201 {
		t.Fatalf("create decision task after rotation: %d %v", code, out)
	}
	e.rt.Wait()

	if len(chatAuths) < 2 || chatAuths[0] != "Bearer or-key-1" {
		t.Fatalf("unexpected chat auths: %v", chatAuths)
	}
	if len(decAuths) < 3 || decAuths[0] != "Bearer or-key-1" || decAuths[len(decAuths)-1] != "Bearer or-key-2" {
		t.Fatalf("unexpected decision auths: %v", decAuths)
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
