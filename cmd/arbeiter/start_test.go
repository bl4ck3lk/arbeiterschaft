package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestStartAndStopScripts(t *testing.T) {
	for _, scenario := range []string{"fresh", "existing", "docker-down", "build-fails", "not-ready", "no-browser"} {
		t.Run(scenario, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "copy with spaces")
			if err := os.MkdirAll(filepath.Join(dir, "fakebin"), 0o755); err != nil {
				t.Fatal(err)
			}
			write := func(name, body string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			for _, name := range []string{"start", "stop"} {
				b, err := os.ReadFile(filepath.Join("..", "..", name))
				if err != nil {
					t.Fatal(err)
				}
				write(name, string(b))
			}
			write("fakebin/docker", `#!/bin/sh
echo "$*" >> "$SCRIPT_FIXTURE/commands"
case "$*" in
  info) [ "$SCENARIO" != docker-down ] ;;
  'compose version') exit 0 ;;
  build*)
    mkdir -p bin/setup
    printf '#!/bin/sh\nmkdir -p definitions/test-app\nprintf "saved settings\\n" > .env\n' > bin/setup/arbeiter
    chmod +x bin/setup/arbeiter ;;
  'compose up --build -d') [ "$SCENARIO" != build-fails ] ;;
  'compose exec -T app /arbeiter browser-url')
    [ "$SCENARIO" != not-ready ] || exit 1
    printf 'http://test.localhost:8081/claim/#token=private-token\n' ;;
  'compose stop') exit 0 ;;
  *) exit 99 ;;
esac
`)
			for _, opener := range []string{"open", "xdg-open"} {
				write("fakebin/"+opener, "#!/bin/sh\n[ \"$SCENARIO\" != no-browser ] || exit 1\nprintf '%s' \"$1\" > \"$SCRIPT_FIXTURE/opened\"\n")
			}
			if scenario != "fresh" {
				write(".env", "original settings\n")
			}
			cmd := exec.Command("sh", "-c", `umask 022; exec sh "$1"`, "sh", filepath.Join(dir, "start"))
			cmd.Env = append(os.Environ(), "PATH="+filepath.Join(dir, "fakebin")+":"+os.Getenv("PATH"), "SCRIPT_FIXTURE="+dir, "SCENARIO="+scenario)
			out, err := cmd.CombinedOutput()
			failed := scenario == "docker-down" || scenario == "build-fails" || scenario == "not-ready"
			if (err != nil) != failed {
				t.Fatalf("error=%v output=%s", err, out)
			}
			if scenario == "fresh" {
				for path, want := range map[string]os.FileMode{"definitions/test-app": 0o755, "bin/start.log": 0o600} {
					info, err := os.Stat(filepath.Join(dir, path))
					if err != nil {
						t.Fatal(err)
					}
					if info.Mode().Perm() != want {
						t.Errorf("%s mode = %04o, want %04o", path, info.Mode().Perm(), want)
					}
				}
			}
			env, _ := os.ReadFile(filepath.Join(dir, ".env"))
			if scenario != "fresh" && string(env) != "original settings\n" {
				t.Fatal("existing settings changed")
			}
			opened, _ := os.ReadFile(filepath.Join(dir, "opened"))
			if failed {
				if len(opened) > 0 || strings.Contains(string(out), "✓ App is running") {
					t.Fatal("reported success after failure")
				}
				return
			}
			if scenario == "no-browser" {
				if !strings.Contains(string(out), "#token=private-token") {
					t.Fatal("missing fallback setup link")
				}
			} else if !strings.Contains(string(opened), "#token=private-token") || strings.Contains(string(out), "private-token") {
				t.Fatal("token missing from browser link or leaked into normal output")
			}
			stop := exec.Command("sh", filepath.Join(dir, "stop"))
			stop.Env = cmd.Env
			if out, err := stop.CombinedOutput(); err != nil {
				t.Fatalf("stop: %v %s", err, out)
			}
			trace, _ := os.ReadFile(filepath.Join(dir, "commands"))
			if !strings.Contains(string(trace), "compose stop") || strings.Contains(string(trace), "down") {
				t.Fatal("stop must preserve containers and volumes")
			}
		})
	}
}
