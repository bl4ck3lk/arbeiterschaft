package install

import (
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestDerive(t *testing.T) {
	n, err := Derive("my-app", 8081, "http://my-app.localhost:8081")
	if err != nil {
		t.Fatal(err)
	}
	if n.Project != "arbeiter-my-app" || n.CookieName != "arb_my_app_session" || n.PGVolume != "arbeiter-my-app-pgdata" {
		t.Fatalf("unexpected names: %+v", n)
	}
	for _, id := range []string{"A", "ab", "1abc", "a--b", "a_b", "abc-"} {
		if _, err := Derive(id, 8081, "http://x.localhost"); err == nil {
			t.Errorf("id %q should be rejected", id)
		}
	}
}

func TestValidateOrigin(t *testing.T) {
	for _, o := range []string{"http://a.localhost:8080", "https://app.example.com"} {
		if err := ValidateOrigin(o); err != nil {
			t.Errorf("%s: %v", o, err)
		}
	}
	for _, o := range []string{"ftp://a", "http://a/", "http://a/p", "http://u@a", "HTTP://A", "a.localhost", "http://a?x=1", "http://a:99999", "http://a:0", "http://a:80", "https://a:443"} {
		if err := ValidateOrigin(o); err == nil {
			t.Errorf("%s should be rejected", o)
		}
	}
}

func TestRegistryConflicts(t *testing.T) {
	r := Registry{Path: filepath.Join(t.TempDir(), "r.json")}
	p1, p2 := freePort(t), freePort(t)
	a, _ := Derive("app-a", p1, fmt.Sprintf("http://a.localhost:%d", p1))
	if err := r.Register(a, "/x/a"); err != nil {
		t.Fatal(err)
	}
	if err := r.Register(a, "/x/a"); err != nil { // same dir may re-run
		t.Fatal(err)
	}
	dupID, _ := Derive("app-a", p2, fmt.Sprintf("http://a.localhost:%d", p2))
	if err := r.Register(dupID, "/x/b"); err == nil || !strings.Contains(err.Error(), "app ID") {
		t.Fatalf("want ID conflict, got %v", err)
	}
	dupPort, _ := Derive("app-b", p1, fmt.Sprintf("http://b.localhost:%d", p1))
	if err := r.Register(dupPort, "/x/b"); err == nil || !strings.Contains(err.Error(), "port") {
		t.Fatalf("want port conflict, got %v", err)
	}
}

func TestConcurrentSetupsCannotBothClaimOneID(t *testing.T) {
	r := Registry{Path: filepath.Join(t.TempDir(), "r.json")}
	var wg sync.WaitGroup
	var mu sync.Mutex
	won := 0
	var ports [8]int
	for i := range ports {
		ports[i] = freePort(t)
	}
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			n, _ := Derive("same-id", ports[i], fmt.Sprintf("http://a.localhost:%d", ports[i]))
			if r.Register(n, fmt.Sprintf("/x/%d", i)) == nil {
				mu.Lock()
				won++
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	es, _ := r.load()
	if won != 1 || len(es) != 1 {
		t.Fatalf("won=%d entries=%d: exactly one installation may hold an ID", won, len(es))
	}
}

func TestRerunKeepsOtherEntriesAndRejectsEmptyDir(t *testing.T) {
	r := Registry{Path: filepath.Join(t.TempDir(), "r.json")}
	a, _ := Derive("app-a", freePort(t), "http://a.localhost:8080")
	b, _ := Derive("app-b", freePort(t), "http://b.localhost:8080")
	r.Register(b, "/x/b")
	r.Register(a, "/x/a")
	r.Register(a, "/x/a") // rerun must keep the other entry intact
	if es, _ := r.load(); len(es) != 2 {
		t.Fatalf("entries: %+v", es)
	}
	if err := r.Register(Names{}, ""); err == nil {
		t.Fatal("an empty directory must be rejected")
	}
}

// freePort returns a port that was free a moment ago, so tests do not depend on fixed numbers.
func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}
