package install

import (
	"net"
	"path/filepath"
	"strconv"
	"testing"
)

func TestSuggestAvoidsRegisteredNamesPortsAndListeners(t *testing.T) {
	r := Registry{Path: filepath.Join(t.TempDir(), "registry.json")}
	first, err := r.Suggest("/copies/my-app")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Register(first, "/copies/my-app"); err != nil {
		t.Fatal(err)
	}
	second, err := r.Suggest("/other/my-app")
	if err != nil {
		t.Fatal(err)
	}
	if first.AppID == second.AppID || first.Port == second.Port {
		t.Fatal("reused registered ID or port")
	}
	l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(second.Port)))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	third, err := r.Suggest("/copies/Invalid Folder Name")
	if err != nil {
		t.Fatal(err)
	}
	if third.Port == second.Port {
		t.Fatal("selected occupied port")
	}
	if _, err := Derive(third.AppID, third.Port, third.Origin); err != nil {
		t.Fatal(err)
	}
}
