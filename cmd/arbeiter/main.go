// Command arbeiter runs and sets up an agent app installation.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/bl4ck3lk/arbeiterschaft/internal/api"
	"github.com/bl4ck3lk/arbeiterschaft/internal/auth"
	"github.com/bl4ck3lk/arbeiterschaft/internal/defs"
	"github.com/bl4ck3lk/arbeiterschaft/internal/install"
	"github.com/bl4ck3lk/arbeiterschaft/internal/llm"
	"github.com/bl4ck3lk/arbeiterschaft/internal/migrate"
	"github.com/bl4ck3lk/arbeiterschaft/internal/runtime"
	"github.com/bl4ck3lk/arbeiterschaft/internal/server"
	"github.com/bl4ck3lk/arbeiterschaft/internal/tools"
	"github.com/bl4ck3lk/arbeiterschaft/internal/ui"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: arbeiter setup|serve|migrate|browser-url|token claim|reset|import [dir]|import --seed-agent <name>|export <dir>|mcp register <name> <url>|credential-reset")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "setup":
		err = setup(os.Args[2:])
	case "serve":
		err = serve()
	case "migrate":
		err = runMigrate()
	case "token":
		err = token(os.Args[2:])
	case "browser-url":
		err = browserURL()
	case "import":
		err = importDefs(os.Args[2:])
	case "export":
		err = exportDefs(os.Args[2:])
	case "mcp":
		err = mcpCmd(os.Args[2:])
	case "credential-reset":
		err = credentialReset()
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		log.Fatalf("arbeiter: %v", err)
	}
}

func setup(args []string) error {
	fs := flag.NewFlagSet("setup", flag.ExitOnError)
	auto := fs.Bool("auto", false, "choose an unused app ID and port")
	id := fs.String("id", "", "unique app ID")
	port := fs.Int("port", 0, "host port, bound to 127.0.0.1")
	origin := fs.String("origin", "", "public origin, e.g. http://myapp.localhost:8081")
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("cannot find the home directory: %w", err)
	}
	reg := fs.String("registry", filepath.Join(home, ".arbeiterschaft", "installations.json"), "host installation registry")
	fs.Parse(args)

	dir, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("cannot find the current directory: %w", err)
	}
	if _, err := os.Stat(".env"); err == nil {
		return errors.New(".env already exists; names are preserved across upgrades, so setup will not overwrite it")
	}
	var n install.Names
	if *auto {
		if *id != "" || *port != 0 || *origin != "" {
			return errors.New("-auto cannot be combined with -id, -port, or -origin")
		}
		n, err = (install.Registry{Path: *reg}).Suggest(dir)
	} else {
		n, err = install.Derive(*id, *port, *origin)
	}
	if err != nil {
		return err
	}
	if err := os.MkdirAll(n.ImportDir, 0o755); err != nil {
		return err
	}
	if n.DBPassword, err = install.NewPassword(); err != nil {
		return err
	}
	// O_EXCL makes the no-overwrite promise hold even if another setup creates .env in between.
	// Only the setup that created .env may register, so a loser never touches the winner's entry.
	f, err := os.OpenFile(".env", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("creating .env: %w", err)
	}
	_, err = f.WriteString(n.Env())
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = install.Registry{Path: *reg}.Register(n, dir)
	}
	if err != nil {
		os.Remove(".env") // never leave a .env that has no registration, or a partial file
		return err
	}
	if *auto {
		fmt.Printf("Created installation %s at %s\n", n.AppID, n.Origin)
	} else {
		fmt.Print(n.Summary())
		fmt.Println("\nWrote .env. Start with: ./start")
	}
	return nil
}

func dbURL() (string, error) {
	u := os.Getenv("DATABASE_URL")
	if u == "" {
		return "", errors.New("DATABASE_URL is not set")
	}
	return u, nil
}

func runMigrate() error {
	u, err := dbURL()
	if err != nil {
		return err
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, u)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	return migrate.Run(ctx, conn, migrate.Embedded())
}

// token issues a claim or reset token. Run it on the Docker host with
// `docker compose exec app /arbeiter token claim`.
func token(args []string) error {
	if len(args) != 1 || (args[0] != "claim" && args[0] != "reset") {
		return errors.New("usage: arbeiter token claim|reset")
	}
	u, err := dbURL()
	if err != nil {
		return err
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, u)
	if err != nil {
		return err
	}
	defer pool.Close()
	tok, err := (&auth.Service{DB: pool}).IssueToken(ctx, args[0])
	if err != nil {
		return err
	}
	fmt.Println(tok)
	return nil
}

func serve() error {
	u, err := dbURL()
	if err != nil {
		return err
	}
	origin := os.Getenv("APP_PUBLIC_ORIGIN")
	if err := install.ValidateOrigin(origin); err != nil {
		return fmt.Errorf("APP_PUBLIC_ORIGIN: %w", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// The database may still be starting; retry briefly.
	var conn *pgx.Conn
	for i := 0; i < 30; i++ {
		if conn, err = pgx.Connect(ctx, u); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	if err != nil {
		return err
	}
	err = migrate.Run(ctx, conn, migrate.Embedded())
	if err == nil {
		_, err = conn.Exec(ctx, `INSERT INTO installation (app_id) VALUES ($1) ON CONFLICT DO NOTHING`, os.Getenv("APP_ID"))
	}
	conn.Close(ctx)
	if err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, u)
	if err != nil {
		return err
	}
	defer pool.Close()

	keys, err := openKeyring(ctx, pool, envOr("KEY_DIR", "/key"))
	if err != nil {
		return err
	}
	if err := defs.ImportIfEmpty(ctx, pool, envOr("IMPORT_DIR", "/import")); err != nil {
		return fmt.Errorf("import definitions: %w", err)
	}
	rt := runtime.New(pool, keys, os.Getenv("APP_ENABLE_SCRIPTED") == "1")
	tools.RegisterWebTools(rt.Tools) // before Start: recovered runs resolve their tools at once
	rt.Start(ctx)
	if rt.ScriptedEnabled {
		registerFixtureTools(rt)
	}
	defer drainRuntime(rt) // registered after pool.Close, so it runs first
	a := &auth.Service{DB: pool, CookieName: os.Getenv("APP_COOKIE_NAME"), Secure: strings.HasPrefix(origin, "https://")}
	if a.CookieName == "" {
		return errors.New("APP_COOKIE_NAME is not set")
	}
	// Loopback by default: a bare `serve` must not expose the app on every interface.
	// The container sets APP_LISTEN=0.0.0.0:8080 and Compose publishes the port on 127.0.0.1 only.
	listen := os.Getenv("APP_LISTEN")
	if listen == "" {
		listen = "127.0.0.1:8080"
	}
	srv := &http.Server{Addr: listen, Handler: server.New(server.Config{UI: ui.FS(), DB: pool, Auth: a, Origin: origin, API: (&api.API{RT: rt, SessionLive: a.SessionLive}).Handler()}), ReadHeaderTimeout: 10 * time.Second}
	drained := make(chan struct{})
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := srv.Shutdown(sctx); err != nil {
			log.Printf("shutdown: %v", err)
		}
		close(drained)
	}()
	log.Printf("serving %s on %s", origin, listen)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-drained // ListenAndServe returns when Shutdown starts; wait until requests finish before the pool closes
	return nil
}

func withPool(f func(context.Context, *pgxpool.Pool) error) error {
	u, err := dbURL()
	if err != nil {
		return err
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, u)
	if err != nil {
		return err
	}
	defer pool.Close()
	return f(ctx, pool)
}

// importDefs publishes a new revision for each Markdown file that differs from
// the current revision. Browser revisions stay in history.
func importDefs(args []string) error {
	if len(args) > 0 && args[0] == "--seed-agent" {
		if len(args) != 2 {
			return errors.New("usage: arbeiter import --seed-agent <name> < agent.md")
		}
		body, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		return withPool(func(ctx context.Context, pool *pgxpool.Pool) error {
			_, _, err := defs.CurrentBody(ctx, pool, "agent", args[1])
			if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			_, err = defs.Create(ctx, pool, "agent", args[1], string(body), "import")
			return err
		})
	}
	dir := envOr("IMPORT_DIR", "/import")
	if len(args) > 0 {
		dir = args[0]
	}
	return withPool(func(ctx context.Context, pool *pgxpool.Pool) error {
		rep, err := defs.ImportDir(ctx, pool, dir)
		var ve *defs.ValidationError
		if errors.As(err, &ve) {
			for _, p := range ve.Problems {
				fmt.Fprintln(os.Stderr, "  "+p)
			}
			return errors.New("import refused: nothing was published")
		}
		if err != nil {
			// Files are published one by one, so a failure part-way leaves earlier ones published. Say which.
			fmt.Fprintf(os.Stderr, "import stopped part-way. Already published: created %d, updated %d, unchanged %d\n",
				len(rep.Created), len(rep.Updated), len(rep.Unchanged))
			for _, l := range append(rep.Created, rep.Updated...) {
				fmt.Fprintln(os.Stderr, "  "+l)
			}
			return err
		}
		fmt.Printf("created %d, updated %d, unchanged %d\n", len(rep.Created), len(rep.Updated), len(rep.Unchanged))
		return nil
	})
}

// exportDefs writes the current revisions to Markdown files in dir.
func exportDefs(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: arbeiter export <dir>")
	}
	return withPool(func(ctx context.Context, pool *pgxpool.Pool) error {
		n, err := defs.ExportDir(ctx, pool, args[0])
		if err == nil {
			fmt.Printf("wrote %d definitions to %s\n", n, args[0])
		}
		return err
	})
}

func isBlockedMCPHost(h string) bool {
	h = strings.TrimSuffix(strings.ToLower(h), ".")
	if h == "metadata.google.internal" || h == "metadata" {
		return true
	}
	ip, err := netip.ParseAddr(strings.Trim(h, "[]"))
	return err == nil && llm.BlockedAddr(ip)
}

// mcpCmd registers or updates an MCP server and refreshes its discovered tools.
func mcpCmd(args []string) error {
	if len(args) != 3 || args[0] != "register" {
		return errors.New("usage: arbeiter mcp register <name> <url>")
	}
	name, rawURL := args[1], args[2]
	if !tools.ServerNameRe.MatchString(name) {
		return errors.New("name must be lowercase letters, digits and dashes, starting with a letter")
	}
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || isBlockedMCPHost(u.Hostname()) {
		return errors.New("url must be an http(s) URL without credentials, and not a link-local or metadata address")
	}
	return withPool(func(ctx context.Context, pool *pgxpool.Pool) error {
		keys, err := openKeyring(ctx, pool, envOr("KEY_DIR", "/key"))
		if err != nil {
			return err
		}
		var id int64
		if err := pool.QueryRow(ctx, `INSERT INTO mcp_servers (name, url) VALUES ($1, $2)
			ON CONFLICT (name) DO UPDATE SET url = EXCLUDED.url RETURNING id`, name, rawURL).Scan(&id); err != nil {
			return err
		}
		reg := tools.NewRegistry(pool, keys)
		var rerr error
		for i := 0; i < 15; i++ {
			if rerr = reg.Refresh(ctx, id); rerr == nil {
				break
			}
			time.Sleep(time.Second)
		}
		if rerr != nil {
			return fmt.Errorf("registered server %q, but tool discovery failed: %w", name, rerr)
		}
		var count int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM mcp_tools WHERE server_id=$1 AND usable`, id).Scan(&count); err != nil {
			return err
		}
		fmt.Printf("registered MCP server %q (%s): %d usable tools\n", name, rawURL, count)
		return nil
	})
}

// registerFixtureTools adds a harmless recording tool to fixture builds so
// approval flows can be exercised in the browser.
func registerFixtureTools(rt *runtime.Runtime) {
	rt.Tools.Register(&tools.Tool{
		Identity: "fixture_record", Description: "Records a note. Fixture builds only.",
		Schema: json.RawMessage(`{"type":"object","properties":{"note":{"type":"string"}}}`),
		Call: func(ctx context.Context, args json.RawMessage) (string, bool, error) {
			return "recorded: " + string(args), false, nil
		},
	})
}

// drainRuntime waits for in-flight work to finish, so the pool does not close under it.
// It gives up after a bound, because a model call can outlast a shutdown.
func drainRuntime(rt *runtime.Runtime) {
	done := make(chan struct{})
	go func() { rt.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		log.Printf("shutdown: work still running after 20s; leaving it to be recovered")
	}
}
