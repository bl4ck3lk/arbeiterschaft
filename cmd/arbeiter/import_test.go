package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/bl4ck3lk/arbeiterschaft/internal/defs"
	"github.com/bl4ck3lk/arbeiterschaft/internal/testdb"
)

func TestSeedAgentPreservesBrowserEdits(t *testing.T) {
	ctx := t.Context()
	pool := testdb.Pool(t)
	t.Setenv("DATABASE_URL", os.Getenv("TEST_DATABASE_URL"))
	dir := t.TempDir()
	t.Setenv("IMPORT_DIR", dir)
	if err := os.Mkdir(filepath.Join(dir, "agents"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agents/main.md"), []byte("stale"), 0644); err != nil {
		t.Fatal(err)
	}
	mainRev, err := defs.Create(ctx, pool, "agent", "main", "browser edit", "owner")
	if err != nil {
		t.Fatal(err)
	}
	seed := func() {
		f, err := os.Open("../../toolbox/ops-analyst.example.md")
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		before := os.Stdin
		os.Stdin = f
		defer func() { os.Stdin = before }()
		if err := importDefs([]string{"--seed-agent", "ops-analyst"}); err != nil {
			t.Fatal(err)
		}
	}
	seed()
	rev, _, err := defs.CurrentBody(ctx, pool, "agent", "ops-analyst")
	if err != nil {
		t.Fatal(err)
	}
	edited, err := defs.Save(ctx, pool, "agent", "ops-analyst", "custom instructions", "owner", rev)
	if err != nil {
		t.Fatal(err)
	}
	seed()
	for name, want := range map[string]int64{"main": mainRev, "ops-analyst": edited} {
		if got, _, err := defs.CurrentBody(ctx, pool, "agent", name); err != nil || got != want {
			t.Errorf("%s revision = %d, want %d: %v", name, got, want, err)
		}
	}
}
