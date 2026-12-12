package install

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// Entry is one installation recorded on this host.
type Entry struct {
	AppID string `json:"app_id"`
	Port  int    `json:"port"`
	Dir   string `json:"dir"`
}

// Registry is a host-wide list of installations, used to reject conflicts.
type Registry struct{ Path string }

// Suggest chooses names for a new copy. Register checks again before committing,
// so a concurrent setup cannot claim the same names or port.
func (r Registry) Suggest(dir string) (Names, error) {
	unlock, err := r.lock()
	if err != nil {
		return Names{}, err
	}
	defer unlock()
	es, err := r.load()
	if err != nil {
		return Names{}, err
	}
	base := strings.ToLower(filepath.Base(dir))
	if _, err := Derive(base, 8081, "http://app.localhost:8081"); err != nil {
		base = "arbeiterschaft"
	}
	id := base
	for suffix := 2; ; suffix++ {
		used := false
		for _, e := range es {
			if e.AppID == id {
				used = true
				break
			}
		}
		if !used {
			break
		}
		short := base
		if len(short) > 20 {
			short = strings.TrimRight(short[:20], "-")
		}
		id = fmt.Sprintf("%s-%d", short, suffix)
	}
	for port := 8081; port <= 65535; port++ {
		used := false
		for _, e := range es {
			if e.Port == port {
				used = true
				break
			}
		}
		if used {
			continue
		}
		l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			continue
		}
		l.Close()
		return Derive(id, port, fmt.Sprintf("http://%s.localhost:%d", id, port))
	}
	return Names{}, errors.New("no free local port; stop an unused installation and try again")
}

func (r Registry) load() ([]Entry, error) {
	b, err := os.ReadFile(r.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var es []Entry
	if err := json.Unmarshal(b, &es); err != nil {
		return nil, fmt.Errorf("installation registry %s is not valid JSON: %w", r.Path, err)
	}
	return es, nil
}

// lock takes an exclusive lock on the registry for the whole read-check-write.
func (r Registry) lock() (func(), error) {
	if err := os.MkdirAll(filepath.Dir(r.Path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(r.Path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() { syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
}

func (r Registry) save(es []Entry) error {
	b, err := json.MarshalIndent(es, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(r.Path), ".installations-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), r.Path)
}

// Register records a new installation or fails on an ID or port conflict.
// The same directory may re-run setup; its own entry is replaced.
func (r Registry) Register(n Names, dir string) error {
	if dir == "" {
		return errors.New("installation directory is unknown")
	}
	unlock, err := r.lock()
	if err != nil {
		return err
	}
	defer unlock()
	es, err := r.load()
	if err != nil {
		return err
	}
	var kept []Entry
	for _, e := range es {
		if e.Dir == dir {
			continue
		}
		if e.AppID == n.AppID {
			return fmt.Errorf("app ID %q is already used by the installation in %s", n.AppID, e.Dir)
		}
		if e.Port == n.Port {
			return fmt.Errorf("port %d is already used by app %q in %s", n.Port, e.AppID, e.Dir)
		}
		kept = append(kept, e)
	}
	// A port taken by another process also conflicts, unless this directory already owns it.
	if l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", n.Port)); err != nil {
		if !ownsPort(es, dir, n.Port) {
			return fmt.Errorf("port %d is not free on 127.0.0.1", n.Port)
		}
	} else {
		l.Close()
	}
	return r.save(append(kept, Entry{AppID: n.AppID, Port: n.Port, Dir: dir}))
}

func ownsPort(es []Entry, dir string, port int) bool {
	for _, e := range es {
		if e.Dir == dir && e.Port == port {
			return true
		}
	}
	return false
}
