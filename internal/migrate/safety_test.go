package migrate

import (
	"context"
	"io/fs"
	"testing"
	"testing/fstest"
)

// A database that is ahead of the binary must be refused before any new migration runs on it.
func TestIncompatibleDatabaseIsNotModified(t *testing.T) {
	c := conn(t)
	ctx := context.Background()
	two := fstest.MapFS{"0001_a.sql": {Data: []byte("SELECT 1")}, "0002_b.sql": {Data: []byte("SELECT 2")}}
	if err := Run(ctx, c, two); err != nil {
		t.Fatal(err)
	}
	c.Exec(ctx, `INSERT INTO schema_migrations (version,name,checksum) VALUES (9,'0009_future','x')`)
	next := fstest.MapFS{
		"0001_a.sql": {Data: []byte("SELECT 1")},
		"0002_b.sql": {Data: []byte("SELECT 2")},
		"0003_c.sql": {Data: []byte("CREATE TABLE must_not_exist (id int)")},
	}
	if err := Run(ctx, c, next); err == nil {
		t.Fatal("expected unknown-migration error")
	}
	var n int
	c.QueryRow(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_name='must_not_exist'`).Scan(&n)
	if n != 0 {
		t.Fatal("a pending migration ran on an incompatible database")
	}
}

// Tasks that exist before the budget migration get working limits, not zeros.
func TestBudgetMigrationBackfillsExistingTasks(t *testing.T) {
	c := conn(t)
	ctx := context.Background()
	all := Embedded()
	files, _ := fs.Glob(all, "*.sql")
	before := fstest.MapFS{}
	for _, f := range files {
		if f < "0006" {
			b, _ := fs.ReadFile(all, f)
			before[f] = &fstest.MapFile{Data: b}
		}
	}
	if err := Run(ctx, c, before); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, `INSERT INTO tasks (id, title, input) VALUES ('old','t','i')`); err != nil {
		t.Fatal(err)
	}
	if err := Run(ctx, c, all); err != nil {
		t.Fatal(err)
	}
	var tl, wt int64
	var nl, wn int
	c.QueryRow(ctx, `SELECT token_limit, wrap_tokens, turn_limit, wrap_turns FROM tasks WHERE id='old'`).Scan(&tl, &wt, &nl, &wn)
	if tl != 200000 || nl != 20 || wt != 20000 || wn != 1 {
		t.Fatalf("limits %d %d %d %d", tl, wt, nl, wn)
	}
}

// A pending question of an ask_owner call that is still running is linked to that call by migration 0009.
func TestRecoveryMigrationLinksAnOpenQuestionToItsCall(t *testing.T) {
	c := conn(t)
	ctx := context.Background()
	all := Embedded()
	files, _ := fs.Glob(all, "*.sql")
	before := fstest.MapFS{}
	for _, f := range files {
		if f < "0009" {
			b, _ := fs.ReadFile(all, f)
			before[f] = &fstest.MapFile{Data: b}
		}
	}
	if err := Run(ctx, c, before); err != nil {
		t.Fatal(err)
	}
	var run, inv, q int64
	for _, s := range []string{
		`INSERT INTO tasks (id, title, input, status) VALUES ('t','t','i','needs_input')`,
	} {
		if _, err := c.Exec(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	c.QueryRow(ctx, `INSERT INTO runs (task_id, agent, status) VALUES ('t','main','running') RETURNING id`).Scan(&run)
	if err := c.QueryRow(ctx, `INSERT INTO tool_invocations (task_id, run_id, call_id, tool, args, args_sha256, decision, decision_source, status)
		VALUES ('t',$1,'c','ask_owner','{"question":"which one?"}','h','allow','tool_default','running') RETURNING id`, run).Scan(&inv); err != nil {
		t.Fatal(err)
	}
	c.QueryRow(ctx, `INSERT INTO questions (task_id, run_id, question) VALUES ('t',$1,'which one?') RETURNING id`, run).Scan(&q)
	if err := Run(ctx, c, all); err != nil {
		t.Fatal(err)
	}
	var got *int64
	c.QueryRow(ctx, `SELECT invocation_id FROM questions WHERE id=$1`, q).Scan(&got)
	if got == nil || *got != inv {
		t.Fatalf("question not linked: %v", got)
	}
}

// Existing connections and tasks migrate cleanly across 0014, which adds the systemone format and tasks.questions.
func TestSystemOneMigration(t *testing.T) {
	c := conn(t)
	ctx := context.Background()
	all := Embedded()
	files, _ := fs.Glob(all, "*.sql")
	before := fstest.MapFS{}
	for _, f := range files {
		if f < "0014" {
			b, _ := fs.ReadFile(all, f)
			before[f] = &fstest.MapFile{Data: b}
		}
	}
	if err := Run(ctx, c, before); err != nil {
		t.Fatal(err)
	}
	var connID int64
	if err := c.QueryRow(ctx, `INSERT INTO connections (name, api_format, base_url) VALUES ('old-conn', 'openai', 'https://api.openai.com') RETURNING id`).Scan(&connID); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, `INSERT INTO profiles (name, connection_id, model) VALUES ('old-prof', $1, 'gpt-4o')`, connID); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, `INSERT INTO tasks (id, title, input) VALUES ('old-task', 't', 'i')`); err != nil {
		t.Fatal(err)
	}
	if err := Run(ctx, c, all); err != nil {
		t.Fatal(err)
	}
	var isNull bool
	if err := c.QueryRow(ctx, `SELECT questions IS NULL FROM tasks WHERE id='old-task'`).Scan(&isNull); err != nil || !isNull {
		t.Fatalf("expected old task questions to be NULL, got %v (err=%v)", isNull, err)
	}
	var oldMode string
	if err := c.QueryRow(ctx, `SELECT mode FROM profiles WHERE name='old-prof'`).Scan(&oldMode); err != nil || oldMode != "chat" {
		t.Fatalf("expected old-prof mode to default to 'chat', got %q (err=%v)", oldMode, err)
	}
	if _, err := c.Exec(ctx, `INSERT INTO profiles (name, connection_id, model, mode) VALUES ('shared-dec', $1, 'typesafe/jev-1.14', 'decision')`, connID); err != nil {
		t.Fatalf("expected decision profile on existing openai connection to succeed: %v", err)
	}
	if _, err := c.Exec(ctx, `INSERT INTO profiles (name, connection_id, model, mode) VALUES ('bad-mode', $1, 'm', 'other')`, connID); err == nil {
		t.Fatal("expected unknown profile mode 'other' to fail CHECK constraint")
	}
	if _, err := c.Exec(ctx, `INSERT INTO connections (name, api_format, base_url) VALUES ('jev', 'systemone', 'https://openrouter.ai/api')`); err != nil {
		t.Fatalf("expected systemone connection to succeed: %v", err)
	}
	if _, err := c.Exec(ctx, `INSERT INTO connections (name, api_format, base_url) VALUES ('bad', 'gemini', 'https://example.com')`); err == nil {
		t.Fatal("expected unknown api_format 'gemini' to fail CHECK constraint")
	}
	if _, err := c.Exec(ctx, `INSERT INTO tasks (id, title, input, questions) VALUES ('dec-task', 'd', 'state', '{"q":{"type":"noul","instructions":"ok?"}}'::jsonb)`); err != nil {
		t.Fatalf("expected decision task insert to succeed: %v", err)
	}
}

func TestSkillResourcesMigration(t *testing.T) {
	c := conn(t)
	ctx := context.Background()
	if err := Run(ctx, c, Embedded()); err != nil {
		t.Fatal(err)
	}
	var defID, revID int64
	if err := c.QueryRow(ctx, `INSERT INTO definitions (kind, name) VALUES ('skill', 'guide') RETURNING id`).Scan(&defID); err != nil {
		t.Fatal(err)
	}
	if err := c.QueryRow(ctx, `INSERT INTO definition_revisions (definition_id, body, author) VALUES ($1, 'Use references.', 'import') RETURNING id`, defID).Scan(&revID); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, `INSERT INTO skill_resources (revision_id, path, content) VALUES ($1, 'references/guide.md', '# Guide')`, revID); err != nil {
		t.Fatalf("insert skill_resource failed: %v", err)
	}
	var content string
	if err := c.QueryRow(ctx, `SELECT content FROM skill_resources WHERE revision_id=$1 AND path='references/guide.md'`, revID).Scan(&content); err != nil || content != "# Guide" {
		t.Fatalf("got content=%q err=%v", content, err)
	}
	if _, err := c.Exec(ctx, `UPDATE skill_resources SET content='changed' WHERE revision_id=$1`, revID); err == nil {
		t.Fatal("skill_resources must be immutable on UPDATE")
	}
	if _, err := c.Exec(ctx, `DELETE FROM skill_resources WHERE revision_id=$1`, revID); err == nil {
		t.Fatal("skill_resources must be immutable on DELETE")
	}
}

func TestUpgradeFrom0014To0016(t *testing.T) {
	c := conn(t)
	ctx := context.Background()
	all := Embedded()
	files, _ := fs.Glob(all, "*.sql")
	through14 := fstest.MapFS{}
	for _, f := range files {
		if f < "0015" {
			b, _ := fs.ReadFile(all, f)
			through14[f] = &fstest.MapFile{Data: b}
		}
	}
	if err := Run(ctx, c, through14); err != nil {
		t.Fatal(err)
	}
	var sum string
	if err := c.QueryRow(ctx, `SELECT checksum FROM schema_migrations WHERE version = 14`).Scan(&sum); err != nil {
		t.Fatal(err)
	}
	const want0014 = "19b3eda31dc1eddc570c44e70e8b6bb9b922e724a0cc894995b5594543b1f429"
	if sum != want0014 {
		t.Fatalf("0014 checksum = %s, want %s", sum, want0014)
	}
	var connID int64
	if err := c.QueryRow(ctx, `INSERT INTO connections (name, api_format, base_url) VALUES ('or', 'openai', 'https://openrouter.ai/api') RETURNING id`).Scan(&connID); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, `INSERT INTO profiles (name, connection_id, model) VALUES ('chat-prof', $1, 'openai/gpt-4o')`, connID); err != nil {
		t.Fatal(err)
	}
	if err := Run(ctx, c, all); err != nil {
		t.Fatalf("upgrade 0014 -> 0016 failed: %v", err)
	}
	var mode string
	if err := c.QueryRow(ctx, `SELECT mode FROM profiles WHERE name='chat-prof'`).Scan(&mode); err != nil || mode != "chat" {
		t.Fatalf("mode = %q err = %v, want chat", mode, err)
	}
	var cnt int
	if err := c.QueryRow(ctx, `SELECT count(*) FROM skill_resources`).Scan(&cnt); err != nil || cnt != 0 {
		t.Fatalf("skill_resources count = %d err = %v, want 0", cnt, err)
	}
}
