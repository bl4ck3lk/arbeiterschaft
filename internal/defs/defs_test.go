package defs_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/bl4ck3lk/arbeiterschaft/internal/defs"
	"github.com/bl4ck3lk/arbeiterschaft/internal/testdb"
)

func TestParse(t *testing.T) {
	d, err := defs.Parse("agent", "helper", "---\ndescription: d\ntools: [a, b]\nmodel_profile: fast\n---\nDo the thing.\n")
	if err != nil || d.Description != "d" || len(d.Tools) != 2 || d.ModelProfile != "fast" || d.Instructions != "Do the thing." {
		t.Fatalf("%+v %v", d, err)
	}
	for name, body := range map[string]string{
		"unknown field": "---\nbogus: 1\n---\nx", "unclosed": "---\ndescription: d\nx", "empty": "---\ndescription: d\n---\n",
	} {
		if _, err := defs.Parse("agent", "helper", body); err == nil {
			t.Errorf("%s should fail", name)
		}
	}
	if _, err := defs.Parse("agent", "Bad Name", "x"); err == nil {
		t.Error("bad name should fail")
	}
}

func TestImportIfEmpty(t *testing.T) {
	pool := testdb.Pool(t)
	ctx := context.Background()
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "agents"), 0o755)
	os.WriteFile(filepath.Join(dir, "agents", "helper.md"), []byte("Help out."), 0o644)
	if err := defs.ImportIfEmpty(ctx, pool, dir); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"main", "helper"} { // main comes from the embedded default
		if _, rev, err := defs.Current(ctx, pool, "agent", n); err != nil || rev == 0 {
			t.Errorf("%s: %v", n, err)
		}
	}
	os.WriteFile(filepath.Join(dir, "agents", "late.md"), []byte("x"), 0o644)
	defs.ImportIfEmpty(ctx, pool, dir) // later runs do nothing
	if _, _, err := defs.Current(ctx, pool, "agent", "late"); err == nil {
		t.Error("second import must not run")
	}
	if _, err := pool.Exec(ctx, `UPDATE definition_revisions SET body='x'`); err == nil {
		t.Error("revisions must be immutable")
	}
	if _, err := pool.Exec(ctx, `DELETE FROM definition_revisions`); err == nil {
		t.Error("revisions must not be deletable")
	}
}

func TestImportRejectsInvalidFileWithoutPartialWrite(t *testing.T) {
	pool := testdb.Pool(t)
	ctx := context.Background()
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "agents"), 0o755)
	os.WriteFile(filepath.Join(dir, "agents", "ok.md"), []byte("fine"), 0o644)
	os.WriteFile(filepath.Join(dir, "agents", "bad.md"), []byte("---\nnope: 1\n---\nx"), 0o644)
	if err := defs.ImportIfEmpty(ctx, pool, dir); err == nil {
		t.Fatal("want error")
	}
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM definitions`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d definitions written", n)
	}
}

func TestParseAcceptsCRLFFrontMatter(t *testing.T) {
	d, err := defs.Parse("agent", "helper", "---\r\ndescription: d\r\nmodel_profile: fast\r\n---\r\nDo the thing.\r\n")
	if err != nil || d.ModelProfile != "fast" || d.Instructions != "Do the thing." {
		t.Fatalf("%+v %v", d, err)
	}
}

// First-start import applies the same rule checks as a browser save.
func TestImportIfEmptyRejectsABadRule(t *testing.T) {
	pool := testdb.Pool(t)
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "agents"), 0o755)
	os.WriteFile(filepath.Join(dir, "agents", "main.md"), []byte("---\ntools: [a]\nrules: [{tool: a, decision: allow, args: {p: {regex: ''}}}]\n---\nx"), 0o644)
	if err := defs.ImportIfEmpty(context.Background(), pool, dir); err == nil {
		t.Fatal("a rule with an empty condition must be refused")
	}
}
