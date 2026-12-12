package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAutomaticSetupPreservesExistingInstallation(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	registry := filepath.Join(t.TempDir(), "installations.json")
	if err := setup([]string{"-auto", "-registry", registry}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(".env")
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(".env")
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("settings permissions: %v", info.Mode())
	}
	for _, line := range strings.Split(string(before), "\n") {
		if path, ok := strings.CutPrefix(line, "APP_IMPORT_DIR="); ok {
			if info, err := os.Stat(path); err != nil || !info.IsDir() {
				t.Fatal("import directory not created")
			}
		}
	}
	if err := setup([]string{"-auto", "-registry", registry}); err == nil {
		t.Fatal("repeat setup overwrote installation")
	}
	after, err := os.ReadFile(".env")
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("settings changed on repeat setup")
	}
}
