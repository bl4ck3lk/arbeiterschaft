package install

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestLoadReturnsPersistedEntriesAndRejectsBadJSON(t *testing.T) {
	r := Registry{Path: filepath.Join(t.TempDir(), "r.json")}
	port := freePort(t)
	a, _ := Derive("app-a", port, fmt.Sprintf("http://a.localhost:%d", port))
	if err := r.Register(a, "/x/a"); err != nil {
		t.Fatal(err)
	}
	if es, err := r.load(); err != nil || len(es) != 1 || es[0].AppID != "app-a" {
		t.Fatalf("es=%+v err=%v", es, err)
	}
	os.WriteFile(r.Path, []byte("{broken"), 0o600)
	if _, err := r.load(); err == nil {
		t.Fatal("a corrupt registry must fail, not look empty")
	}
}
