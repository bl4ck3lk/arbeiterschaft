package defs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/bl4ck3lk/arbeiterschaft/internal/testdb"
	"github.com/jackc/pgx/v5/pgxpool"
)

func seed(t *testing.T) *pgxpool.Pool {
	pool := testdb.Pool(t)
	ctx := context.Background()
	if err := ImportIfEmpty(ctx, pool, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if _, err := Create(ctx, pool, "skill", "cite", "---\ndescription: cite sources\n---\nAlways cite.", "owner"); err != nil {
		t.Fatal(err)
	}
	return pool
}

func TestValidate(t *testing.T) {
	a := map[string]bool{"main": true, "helper": true}
	s := map[string]bool{"cite": true}
	cases := map[string]struct{ kind, name, body, want string }{
		"ok":               {"agent", "main", "---\ndelegates: [helper]\nskills: [cite]\n---\nx", ""},
		"unknown delegate": {"agent", "main", "---\ndelegates: [ghost]\n---\nx", `delegate "ghost"`},
		"self delegate":    {"agent", "main", "---\ndelegates: [main]\n---\nx", "itself"},
		"unknown skill":    {"agent", "main", "---\nskills: [nope]\n---\nx", `skill "nope"`},
		"duplicate tool":   {"agent", "main", "---\ntools: [a, a]\n---\nx", "twice"},
		"bad schema":       {"agent", "main", "---\nresult_schema: {properties: {}}\n---\nx", `"type"`},
		"skill with tools": {"skill", "cite", "---\ntools: [a]\n---\nx", "skill may only"},
		"unknown field":    {"agent", "main", "---\nwat: 1\n---\nx", "wat"},
		"rule unassigned":  {"agent", "main", "---\ntools: [a]\nrules: [{tool: b, decision: allow}]\n---\nx", "does not list"},
		"rule bad regex":   {"agent", "main", "---\ntools: [a]\nrules: [{tool: a, decision: ask, args: {p: {regex: '('}}}]\n---\nx", "bad regex"},
		"rule ok":          {"agent", "main", "---\ntools: [a]\nrules: [{tool: a, decision: ask, args: {p: {regex: 'x+'}}}]\n---\nx", ""},
	}
	for name, c := range cases {
		_, err := Validate(c.kind, c.name, c.body, a, s)
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestConflictingSaveChangesNothing(t *testing.T) {
	pool := seed(t)
	ctx := context.Background()
	rev0, _, _ := CurrentBody(ctx, pool, "agent", "main")
	rev1, err := Save(ctx, pool, "agent", "main", "first edit", "owner", rev0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Save(ctx, pool, "agent", "main", "stale edit", "owner", rev0)
	var ce *ConflictError
	if !errors.As(err, &ce) || ce.Latest != rev1 || ce.LatestBody != "first edit" {
		t.Fatalf("want conflict at %d, got %v", rev1, err)
	}
	cur, body, _ := CurrentBody(ctx, pool, "agent", "main")
	h, _ := History(ctx, pool, "agent", "main")
	if cur != rev1 || body != "first edit" || len(h) != 2 {
		t.Fatalf("conflict changed state: %d %q %d revisions", cur, body, len(h))
	}
}

func TestTwoBrowserSavesRace(t *testing.T) {
	pool := seed(t)
	ctx := context.Background()
	base, _, _ := CurrentBody(ctx, pool, "agent", "main")
	const n = 12
	var wg sync.WaitGroup
	var ok, conflict int
	var mu sync.Mutex
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := Save(ctx, pool, "agent", "main", fmt.Sprintf("edit %d", i), "owner", base)
			mu.Lock()
			defer mu.Unlock()
			var ce *ConflictError
			switch {
			case err == nil:
				ok++
			case errors.As(err, &ce):
				conflict++
			default:
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	h, _ := History(ctx, pool, "agent", "main")
	if ok != 1 || conflict != n-1 || len(h) != 2 {
		t.Fatalf("ok=%d conflict=%d revisions=%d", ok, conflict, len(h))
	}
}

func TestImportRacingBrowserSaveLosesNothing(t *testing.T) {
	pool := seed(t)
	ctx := context.Background()
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "agents"), 0o755)
	for round := 0; round < 8; round++ {
		os.WriteFile(filepath.Join(dir, "agents", "main.md"), []byte(fmt.Sprintf("from import %d", round)), 0o644)
		base, _, _ := CurrentBody(ctx, pool, "agent", "main")
		before, _ := History(ctx, pool, "agent", "main")
		var wg sync.WaitGroup
		var saveErr, impErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, saveErr = Save(ctx, pool, "agent", "main", fmt.Sprintf("browser %d", round), "owner", base)
		}()
		go func() { defer wg.Done(); _, impErr = ImportDir(ctx, pool, dir) }()
		wg.Wait()
		var ce *ConflictError
		if impErr != nil || (saveErr != nil && !errors.As(saveErr, &ce)) {
			t.Fatalf("round %d: import=%v save=%v", round, impErr, saveErr)
		}
		after, _ := History(ctx, pool, "agent", "main")
		want := len(before) + 1 // the import always publishes
		if saveErr == nil {
			want++ // and the browser save when it won the lock
		}
		if len(after) != want {
			t.Fatalf("round %d: %d revisions, want %d (save err %v)", round, len(after), want, saveErr)
		}
		cur, _, _ := CurrentBody(ctx, pool, "agent", "main")
		if cur != after[0].ID {
			t.Fatalf("round %d: pointer %d is not the newest revision %d", round, cur, after[0].ID)
		}
	}
}

func TestProcessStopDuringSave(t *testing.T) {
	pool := seed(t)
	ctx := context.Background()
	base, body0, _ := CurrentBody(ctx, pool, "agent", "main")
	afterRevisionInsert = func() error { return errors.New("process stopped") }
	defer func() { afterRevisionInsert = nil }()
	if _, err := Save(ctx, pool, "agent", "main", "never lands", "owner", base); err == nil {
		t.Fatal("want failure")
	}
	afterRevisionInsert = nil
	cur, body, _ := CurrentBody(ctx, pool, "agent", "main")
	h, _ := History(ctx, pool, "agent", "main")
	if cur != base || body != body0 || len(h) != 1 {
		t.Fatalf("partial save visible: pointer %d, %d revisions", cur, len(h))
	}
	if _, err := Save(ctx, pool, "agent", "main", "later edit", "owner", base); err != nil {
		t.Fatalf("definition unusable after failed save: %v", err)
	}
}

func TestImportExportRoundTripAndAtomicRefusal(t *testing.T) {
	pool := seed(t)
	ctx := context.Background()
	out := t.TempDir()
	if n, err := ExportDir(ctx, pool, out); err != nil || n != 2 {
		t.Fatalf("export: %d %v", n, err)
	}
	rep, err := ImportDir(ctx, pool, out)
	if err != nil || len(rep.Unchanged) != 2 || len(rep.Updated)+len(rep.Created) != 0 {
		t.Fatalf("re-import of an export must change nothing: %+v %v", rep, err)
	}
	// One invalid file refuses the whole import.
	os.WriteFile(filepath.Join(out, "agents", "main.md"), []byte("changed but fine"), 0o644)
	os.WriteFile(filepath.Join(out, "agents", "bad.md"), []byte("---\ndelegates: [ghost]\n---\nx"), 0o644)
	if _, err := ImportDir(ctx, pool, out); err == nil {
		t.Fatal("want refusal")
	}
	if _, body, _ := CurrentBody(ctx, pool, "agent", "main"); strings.Contains(body, "changed but fine") {
		t.Fatal("a refused import published a revision")
	}
	// A file that references a definition created by the same import is valid.
	os.WriteFile(filepath.Join(out, "agents", "bad.md"), []byte("---\ndelegates: [main]\n---\nx"), 0o644)
	rep, err = ImportDir(ctx, pool, out)
	if err != nil || len(rep.Created) != 1 || len(rep.Updated) != 1 {
		t.Fatalf("%+v %v", rep, err)
	}
	// Browser revisions survive an import: history only grows.
	h, _ := History(ctx, pool, "agent", "main")
	if len(h) != 2 {
		t.Fatalf("%d revisions", len(h))
	}
}

func TestResolveBundlesSkills(t *testing.T) {
	pool := seed(t)
	ctx := context.Background()
	rev, _, _ := CurrentBody(ctx, pool, "agent", "main")
	// Default mode is progressive: L1 metadata is listed, full body is loaded on demand.
	rev, err := Save(ctx, pool, "agent", "main", "---\nskills: [cite]\n---\nBe brief.", "owner", rev)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Resolve(ctx, pool, "main")
	if err != nil || !strings.Contains(b.System(), "Be brief.") || !strings.Contains(b.System(), "cite sources") || !strings.Contains(b.System(), "load_skill") || strings.Contains(b.System(), "Always cite.") || b.SkillRev["cite"] == 0 {
		t.Fatalf("progressive system = %q err=%v", b.System(), err)
	}
	// Opting into skill_mode: eager inlines the full skill instructions.
	if _, err := Save(ctx, pool, "agent", "main", "---\nskills: [cite]\nskill_mode: eager\n---\nBe brief.", "owner", rev); err != nil {
		t.Fatal(err)
	}
	b, err = Resolve(ctx, pool, "main")
	if err != nil || !strings.Contains(b.System(), "Be brief.") || !strings.Contains(b.System(), "Always cite.") || b.SkillRev["cite"] == 0 {
		t.Fatalf("eager system = %q err=%v", b.System(), err)
	}
}

func TestValidateResult(t *testing.T) {
	schema := map[string]any{"type": "object", "required": []any{"score"},
		"properties": map[string]any{"score": map[string]any{"type": "integer"}, "tags": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}}}
	ok := []string{`{"score": 3}`, `{"score": 3, "tags": ["a"]}`}
	bad := map[string]string{`not json`: "valid JSON", `{}`: "missing", `{"score": "x"}`: "number", `{"score": 1.5}`: "integer", `{"score":1,"tags":[1]}`: "string", `[1]`: "object"}
	for _, s := range ok {
		if err := ValidateResult(schema, s); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	for s, want := range bad {
		if err := ValidateResult(schema, s); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", s, err)
		}
	}
	if ValidateResult(nil, "free text") != nil {
		t.Error("text results need no schema")
	}
}

// An import that fails part-way publishes nothing: no agent is left pointing at a skill that is missing.
func TestImportIsOneTransaction(t *testing.T) {
	pool := testdb.Pool(t)
	ctx := context.Background()
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "agents"), 0o755)
	os.MkdirAll(filepath.Join(dir, "skills"), 0o755)
	os.WriteFile(filepath.Join(dir, "agents", "main.md"), []byte("---\nskills: [zed]\n---\nUse the skill."), 0o644)
	os.WriteFile(filepath.Join(dir, "skills", "zed.md"), []byte("boom"), 0o644)
	// The skill sorts after the agent. Refuse its revision, so the failure comes after the agent was written.
	if _, err := pool.Exec(ctx, `CREATE FUNCTION refuse_boom() RETURNS trigger AS $$ BEGIN
		IF NEW.body = 'boom' THEN RAISE EXCEPTION 'refused'; END IF; RETURN NEW; END $$ LANGUAGE plpgsql;
		CREATE TRIGGER refuse_boom BEFORE INSERT ON definition_revisions FOR EACH ROW EXECUTE FUNCTION refuse_boom()`); err != nil {
		t.Fatal(err)
	}
	if _, err := ImportDir(ctx, pool, dir); err == nil {
		t.Fatal("the import must fail")
	}
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM definitions`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d definitions were published by a failed import", n)
	}
	pool.Exec(ctx, `DROP TRIGGER refuse_boom ON definition_revisions`)
	rep, err := ImportDir(ctx, pool, dir)
	if err != nil || len(rep.Created) != 2 {
		t.Fatalf("%+v %v", rep, err)
	}
}

func TestRuleForTheDelegationToolNeedsDelegates(t *testing.T) {
	agents := map[string]bool{"h": true, "main": true}
	if _, err := Validate("agent", "main", "---\ndelegates: [h]\nrules: [{tool: delegate, decision: ask}]\n---\nx", agents, nil); err != nil {
		t.Fatalf("a rule for delegate must be accepted when the agent can delegate: %v", err)
	}
	if _, err := Validate("agent", "main", "---\nrules: [{tool: delegate, decision: ask}]\n---\nx", agents, nil); err == nil {
		t.Fatal("a rule for delegate needs delegates")
	}
}

func TestEnumComparesStructurally(t *testing.T) {
	arr := map[string]any{"type": "array", "enum": []any{[]any{"a", "b"}}}
	for text, ok := range map[string]bool{`["a","b"]`: true, `["a b"]`: false, `["a"]`: false} {
		if err := ValidateResult(arr, text); (err == nil) != ok {
			t.Errorf("%s: %v", text, err)
		}
	}
	num := map[string]any{"enum": []any{1, "1"}}
	for text, ok := range map[string]bool{`1`: true, `1.0`: true, `"1"`: true, `true`: false, `2`: false} {
		if err := ValidateResult(num, text); (err == nil) != ok {
			t.Errorf("%s: %v", text, err)
		}
	}
}

func TestRuleForAskOwnerIsAccepted(t *testing.T) {
	agents := map[string]bool{"main": true}
	if _, err := Validate("agent", "main", "---\nrules: [{tool: ask_owner, decision: block}]\n---\nx", agents, nil); err != nil {
		t.Fatalf("every agent has ask_owner, so a rule for it is valid: %v", err)
	}
}

func TestNullTypeIsEnforced(t *testing.T) {
	s := map[string]any{"type": "object", "properties": map[string]any{"deleted": map[string]any{"type": "null"}}}
	for text, ok := range map[string]bool{`{"deleted":null}`: true, `{"deleted":"no"}`: false, `{}`: true} {
		if err := ValidateResult(s, text); (err == nil) != ok {
			t.Errorf("%s: %v", text, err)
		}
	}
}

func TestDecisionAgentValidation(t *testing.T) {
	agents := map[string]bool{"router": true, "handler": true}
	skills := map[string]bool{"cite": true}

	valid := `---
description: Routes tickets
model_profile: jev-prod
on_missing_decision_model: skip
triggers:
  - on: run.completed
    agent: handler
questions:
  department:
    type: choice
    instructions: Pick a team
    criteria:
      billing: Payments and invoices
      tech: Bugs and outages
  urgency:
    type: score
    instructions: Rate urgency
    criteria: [low, medium, high]
  is_refund:
    type: noul
    instructions: Does the user want a refund?
---
`
	d, err := Validate("agent", "router", valid, agents, skills)
	if err != nil {
		t.Fatalf("expected valid decision agent (with empty body), got: %v", err)
	}
	if len(d.Questions) != 3 {
		t.Fatalf("expected 3 questions, got %d", len(d.Questions))
	}
	if _, ok := d.Questions["department"].Criteria.(map[string]string); !ok {
		t.Fatalf("expected choice criteria normalized to map[string]string, got %T", d.Questions["department"].Criteria)
	}
	if _, ok := d.Questions["urgency"].Criteria.([]string); !ok {
		t.Fatalf("expected score criteria normalized to []string, got %T", d.Questions["urgency"].Criteria)
	}

	cases := map[string]struct {
		kind, name, body, want string
	}{
		"choice too few": {
			"agent", "router",
			"---\nquestions:\n  q:\n    type: choice\n    instructions: pick\n    criteria:\n      only: one\n---\n",
			"2 to 255",
		},
		"choice non-string desc": {
			"agent", "router",
			"---\nquestions:\n  q:\n    type: choice\n    instructions: pick\n    criteria:\n      a: 123\n      b: ok\n---\n",
			"must be a string",
		},
		"score too few": {
			"agent", "router",
			"---\nquestions:\n  q:\n    type: score\n    instructions: rate\n    criteria: [one]\n---\n",
			"2 to 10",
		},
		"score too many": {
			"agent", "router",
			"---\nquestions:\n  q:\n    type: score\n    instructions: rate\n    criteria: [a,b,c,d,e,f,g,h,i,j,k]\n---\n",
			"2 to 10",
		},
		"noul with criteria": {
			"agent", "router",
			"---\nquestions:\n  q:\n    type: noul\n    instructions: ok?\n    criteria: [yes, no]\n---\n",
			"do not take criteria",
		},
		"decision with tools": {
			"agent", "router",
			"---\ntools: [web_search]\nquestions:\n  q:\n    type: noul\n    instructions: ok?\n---\n",
			"single-pass",
		},
		"decision with delegates": {
			"agent", "router",
			"---\ndelegates: [handler]\nquestions:\n  q:\n    type: noul\n    instructions: ok?\n---\n",
			"single-pass",
		},
		"decision with skills": {
			"agent", "router",
			"---\nskills: [cite]\nquestions:\n  q:\n    type: noul\n    instructions: ok?\n---\n",
			"single-pass",
		},
		"missing policy on non-decision": {
			"agent", "handler",
			"---\non_missing_decision_model: skip\n---\nHandle it.",
			"only valid on decision agents",
		},
		"bad missing policy": {
			"agent", "router",
			"---\non_missing_decision_model: ignore\nquestions:\n  q:\n    type: noul\n    instructions: ok?\n---\n",
			"must be fail or skip",
		},
		"skill with questions": {
			"skill", "cite",
			"---\nquestions:\n  q:\n    type: noul\n    instructions: ok?\n---\nAlways cite.",
			"skill may only",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Validate(tc.kind, tc.name, tc.body, agents, skills)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got err=%v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestPortableSkillFrontMatterAndResourceValidation(t *testing.T) {
	agents := map[string]bool{"main": true}
	skills := map[string]bool{"pg-guide": true}

	portable := `---
name: pg-guide
description: PostgreSQL tuning guide
license: Apache-2.0
compatibility: postgres >= 15
metadata:
  author: platform
allowed-tools: Bash Read
---
Check query plans with EXPLAIN ANALYZE.`
	d, err := Validate("skill", "pg-guide", portable, agents, skills)
	if err != nil {
		t.Fatalf("expected portable SKILL.md to validate, got: %v", err)
	}
	if d.Description != "PostgreSQL tuning guide" || !strings.Contains(d.Instructions, "EXPLAIN ANALYZE") {
		t.Fatalf("unexpected parsed skill: %+v", d)
	}

	// Unknown fields still fail on skills and agents, and permission fields still fail on skills.
	if _, err := Validate("skill", "pg-guide", "---\nbogus: 1\n---\nx", agents, skills); err == nil {
		t.Fatal("expected unknown field to fail on skill")
	}
	if _, err := Validate("agent", "main", "---\nlicense: MIT\n---\nx", agents, skills); err == nil {
		t.Fatal("expected skill-only portable field to fail on agent")
	}
	if _, err := Validate("agent", "main", "---\ntools: [load_skill]\n---\nx", agents, skills); err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Fatalf("expected reserved load_skill error, got %v", err)
	}
	if _, err := Validate("agent", "main", "---\nskills: [pg-guide]\nskill_mode: invalid\n---\nx", agents, skills); err == nil || !strings.Contains(err.Error(), "skill_mode") {
		t.Fatalf("expected skill_mode error, got %v", err)
	}

	// Resource path checks.
	if _, probs := ValidateResources([]Resource{{Path: "../secret", Content: "x"}}); len(probs) == 0 {
		t.Fatal("expected path traversal rejection")
	}
	if _, probs := ValidateResources([]Resource{{Path: "other/file.txt", Content: "x"}}); len(probs) == 0 {
		t.Fatal("expected unknown top-level dir rejection")
	}
	norm, probs := ValidateResources([]Resource{
		{Path: "scripts/check.sql", Content: "SELECT 1;"},
		{Path: "references/guide.md", Content: "# Guide"},
	})
	if len(probs) > 0 || len(norm) != 2 || norm[0].Path != "references/guide.md" {
		t.Fatalf("unexpected ValidateResources result: norm=%+v probs=%v", norm, probs)
	}
}

func TestExportKeepsBundleIfFlatFileCannotBeWritten(t *testing.T) {
	dir := t.TempDir()
	if err := exportSkill(dir, "guide", []byte("guide"), []Resource{{"assets/data", "original"}}); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "guide.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := exportSkill(dir, "guide", []byte("edited"), nil); err == nil {
		t.Fatal("expected conflicting destination to stop the export")
	}
	if b, err := os.ReadFile(filepath.Join(dir, "guide/assets/data")); err != nil || string(b) != "original" {
		t.Fatalf("lost the previous bundle: %q %v", b, err)
	}
}

func TestRepeatedExportMatchesSkillRevision(t *testing.T) {
	pool := seed(t)
	ctx := context.Background()
	dir := t.TempDir()
	skill := filepath.Join(dir, "skills", "cite")
	rev, body, err := CurrentBody(ctx, pool, "skill", "cite")
	if err != nil {
		t.Fatal(err)
	}
	for i, resources := range [][]Resource{
		nil,
		{{"references/old/file", "old"}, {"scripts/check", "v1"}},
		{{"scripts/check", "v2"}},
		nil,
	} {
		rev, err = SaveWithResources(ctx, pool, "skill", "cite", body, resources, true, "owner", rev)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ExportDir(ctx, pool, dir); err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			if err := os.WriteFile(filepath.Join(skill, "notes.txt"), []byte("keep"), 0644); err != nil {
				t.Fatal(err)
			}
		}
		if rep, err := ImportDir(ctx, pool, dir); err != nil || len(rep.Updated) != 0 || len(rep.Unchanged) != 2 {
			t.Fatalf("export %d: %+v %v", i, rep, err)
		}
	}
	if b, err := os.ReadFile(filepath.Join(skill, "notes.txt")); err != nil || string(b) != "keep" {
		t.Fatal("export changed unrelated files")
	}
	if _, err := os.Stat(filepath.Join(skill, "scripts", "check")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("obsolete resource remains on disk")
	}
}

func TestADKSkillDirectoryImportExportAndResources(t *testing.T) {
	pool := seed(t)
	ctx := context.Background()
	dir := t.TempDir()
	skillDir := filepath.Join(dir, "skills", "pg-guide")
	os.MkdirAll(filepath.Join(skillDir, "references"), 0o755)
	os.MkdirAll(filepath.Join(skillDir, "assets"), 0o755)
	os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: pg-guide\ndescription: Postgres tuning\nlicense: Apache-2.0\nallowed-tools: Bash\n---\nLoad references/indexes.md when optimizing indexes.\n"), 0o644)
	os.WriteFile(filepath.Join(skillDir, "references", "indexes.md"), []byte("Use B-tree by default."), 0o644)
	os.WriteFile(filepath.Join(skillDir, "assets", "template.sql"), []byte("CREATE INDEX CONCURRENTLY idx ON t(c);"), 0o644)
	os.WriteFile(filepath.Join(skillDir, "references", ".DS_Store"), []byte("ignored"), 0o644)

	rep, err := ImportDir(ctx, pool, dir)
	if err != nil || len(rep.Created) != 1 || rep.Created[0] != "skill/pg-guide" {
		t.Fatalf("first import: %+v %v", rep, err)
	}
	// Second identical import is unchanged.
	rep, err = ImportDir(ctx, pool, dir)
	if err != nil || len(rep.Unchanged) != 1 {
		t.Fatalf("second import: %+v %v", rep, err)
	}
	rev1, _, err := CurrentBody(ctx, pool, "skill", "pg-guide")
	if err != nil {
		t.Fatal(err)
	}
	// Editing only an L3 resource publishes a new revision while rev1 keeps the old resource content.
	os.WriteFile(filepath.Join(skillDir, "references", "indexes.md"), []byte("Prefer partial indexes when selective."), 0o644)
	rep, err = ImportDir(ctx, pool, dir)
	if err != nil || len(rep.Updated) != 1 {
		t.Fatalf("resource update import: %+v %v", rep, err)
	}
	rev2, body2, err := CurrentBody(ctx, pool, "skill", "pg-guide")
	if err != nil || rev2 == rev1 {
		t.Fatalf("expected new revision: rev1=%d rev2=%d err=%v", rev1, rev2, err)
	}
	c1, err := ResourceContent(ctx, pool, rev1, "references/indexes.md")
	if err != nil || c1 != "Use B-tree by default." {
		t.Fatalf("rev1 resource = %q err=%v", c1, err)
	}
	c2, err := ResourceContent(ctx, pool, rev2, "references/indexes.md")
	if err != nil || c2 != "Prefer partial indexes when selective." {
		t.Fatalf("rev2 resource = %q err=%v", c2, err)
	}

	// Save without replacing resources carries forward existing L3 files to rev3.
	rev3, err := Save(ctx, pool, "skill", "pg-guide", body2+"\nExtra note.", "owner", rev2)
	if err != nil {
		t.Fatal(err)
	}
	res3, err := Resources(ctx, pool, rev3)
	if err != nil || len(res3) != 2 {
		t.Fatalf("expected 2 carried-forward resources, got %+v err=%v", res3, err)
	}

	// Export writes multi-file skills as skills/<name>/SKILL.md + subdirectories, and 0-resource skills as flat .md.
	outDir := t.TempDir()
	if _, err := ExportDir(ctx, pool, outDir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "skills", "pg-guide", "SKILL.md")); err != nil {
		t.Fatalf("expected SKILL.md export: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "skills", "pg-guide", "references", "indexes.md")); err != nil {
		t.Fatalf("expected references/indexes.md export: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "skills", "cite.md")); err != nil {
		t.Fatalf("expected 0-resource skill cite.md flat export: %v", err)
	}

	// Duplicate flat + directory skill in one import dir is rejected.
	os.WriteFile(filepath.Join(dir, "skills", "pg-guide.md"), []byte("dup"), 0o644)
	if _, err := ImportDir(ctx, pool, dir); err == nil || !strings.Contains(err.Error(), "both") {
		t.Fatalf("expected duplicate skill error, got %v", err)
	}
}
