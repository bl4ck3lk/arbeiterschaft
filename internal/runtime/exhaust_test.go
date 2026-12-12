package runtime

import (
	"context"
	"testing"

	"github.com/bl4ck3lk/arbeiterschaft/internal/testdb"
)

// Budget exhaustion also applies to a task that is waiting for an answer, so Raise limit can recover it.
func TestExhaustAppliesWhileAQuestionIsPending(t *testing.T) {
	pool := testdb.Pool(t)
	ctx := context.Background()
	rt := New(pool, nil, true)
	var run int64
	pool.Exec(ctx, `INSERT INTO tasks (id, title, input, status) VALUES ('t1','t','i','needs_input')`)
	pool.QueryRow(ctx, `INSERT INTO runs (task_id, agent, status) VALUES ('t1','main','running') RETURNING id`).Scan(&run)
	rt.exhaust(ctx, "t1", run, false)
	var ts, rs string
	pool.QueryRow(ctx, `SELECT t.status, r.status FROM tasks t JOIN runs r ON r.task_id=t.id WHERE t.id='t1'`).Scan(&ts, &rs)
	if ts != "budget_exhausted" || rs != "deferred" {
		t.Fatalf("task=%s run=%s", ts, rs)
	}
}

// Arguments hash the same after the database reorders nested keys and rewrites numbers.
func TestCanonArgsSurvivesAJSONBRoundTrip(t *testing.T) {
	pool := testdb.Pool(t)
	ctx := context.Background()
	in := []byte(`{"payload":{"z":1,"a":[2.50,{"y":1e2,"b":9007199254740993}]},"n":1.0}`)
	var back []byte
	if err := pool.QueryRow(ctx, `SELECT $1::jsonb::text`, in).Scan(&back); err != nil {
		t.Fatal(err)
	}
	if a, b := string(canonArgs(in)), string(canonArgs(back)); a != b {
		t.Fatalf("%s != %s", a, b)
	}
	if string(canonArgs(in)) == string(canonArgs([]byte(`{"payload":{"z":2}}`))) {
		t.Fatal("different arguments hash alike")
	}
}

// Every spelling of a number has one form, a huge or tiny one included, and no argument is dropped.
func TestCanonArgsNumbers(t *testing.T) {
	for in, want := range map[string]string{
		`1.0`: `1`, `1e0`: `1`, `100`: `100`, `1e2`: `100`, `0.50`: `0.5`, `5e-1`: `0.5`, `-0.0`: `0`, `0`: `0`,
		`1e-41`: `1e-41`, `1.5e-41`: `15e-42`, `1e999999999`: `1e999999999`, `-1E+3`: `-1000`,
	} {
		got := string(canonArgs([]byte(`{"n":` + in + `,"keep":true}`)))
		if got != `{"keep":true,"n":`+want+`}` {
			t.Errorf("%s: got %s, want n=%s", in, got, want)
		}
	}
}

// An expanded exponent, as JSONB stores it, hashes like the short spelling.
func TestCanonArgsExpandedExponentMatches(t *testing.T) {
	pool := testdb.Pool(t)
	var back []byte
	if err := pool.QueryRow(context.Background(), `SELECT $1::jsonb::text`, []byte(`{"n":1e401,"m":1.5e-41}`)).Scan(&back); err != nil {
		t.Fatal(err)
	}
	if a, b := string(canonArgs([]byte(`{"n":1e401,"m":1.5e-41}`))), string(canonArgs(back)); a != b {
		t.Fatalf("%s != %s", a, b)
	}
}
