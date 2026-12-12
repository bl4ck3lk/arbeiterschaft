package tools

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bl4ck3lk/arbeiterschaft/internal/crypto"
	"github.com/bl4ck3lk/arbeiterschaft/internal/testdb"
)

type egressTestRow struct {
	tool, url, host, address, outcome, errText string
	status                                     *int
	invocation                                 *int64
}

func egressRows(t *testing.T, r *Registry) []egressTestRow {
	t.Helper()
	rows, err := r.DB.Query(context.Background(), `SELECT tool, url, host, address, outcome, status, error, invocation_id FROM egress_log ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []egressTestRow
	for rows.Next() {
		var e egressTestRow
		if err := rows.Scan(&e.tool, &e.url, &e.host, &e.address, &e.outcome, &e.status, &e.errText, &e.invocation); err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
	return out
}

func TestEgressLogRecordsRefusalsAndEachRedirectHop(t *testing.T) {
	reg := NewRegistry(testdb.Pool(t), nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/move" {
			http.Redirect(w, r, "/page?x=1", http.StatusFound)
			return
		}
		w.Write([]byte("hello"))
	}))
	defer srv.Close()
	port := srv.URL[strings.LastIndex(srv.URL, ":")+1:]

	// The address check refuses loopback. The row keeps the dialed address.
	if out, isErr := call(t, (&WebTools{Registry: reg}).fetch, `{"url":"`+srv.URL+`/secret"}`); !isErr {
		t.Fatalf("loopback fetch ran: %q", out)
	}
	// A same-host redirect is two requests, so it is two rows.
	w := &WebTools{Registry: reg, FetchHTTP: &http.Client{CheckRedirect: checkRedirect}}
	if out, isErr := call(t, w.fetch, `{"url":"`+srv.URL+`/move"}`); isErr || !strings.Contains(out, "hello") {
		t.Fatalf("fetch: %v %q", isErr, out)
	}

	got := egressRows(t, reg)
	if len(got) != 3 {
		t.Fatalf("want 3 rows, got %+v", got)
	}
	refused, hop1, hop2 := got[0], got[1], got[2]
	if refused.outcome != "refused" || refused.status != nil || refused.address != "127.0.0.1:"+port ||
		!strings.Contains(refused.errText, "non-public address 127.0.0.1") || refused.url != srv.URL+"/secret" || refused.host != "127.0.0.1" {
		t.Errorf("refused row: %+v", refused)
	}
	if hop1.outcome != "response" || hop1.status == nil || *hop1.status != 302 || hop1.url != srv.URL+"/move" {
		t.Errorf("first hop: %+v", hop1)
	}
	if hop2.outcome != "response" || hop2.status == nil || *hop2.status != 200 || hop2.url != srv.URL+"/page?x=1" || hop2.address != "127.0.0.1:"+port {
		t.Errorf("second hop: %+v", hop2)
	}
	for _, e := range got {
		if e.invocation != nil {
			t.Errorf("a call outside a task has no invocation: %+v", e)
		}
	}
}

func TestEgressLogDeletesRowsOlderThan30Days(t *testing.T) {
	reg := NewRegistry(testdb.Pool(t), nil)
	ctx := context.Background()
	if _, err := reg.DB.Exec(ctx, `INSERT INTO egress_log (tool, method, url, host, outcome, duration_ms, created_at) VALUES
		('web_fetch','GET','https://old.example/','old.example','response',1, now() - interval '31 days'),
		('web_fetch','GET','https://recent.example/','recent.example','response',1, now() - interval '29 days')`); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) }))
	defer srv.Close()
	call(t, (&WebTools{Registry: reg, FetchHTTP: &http.Client{}}).fetch, `{"url":"`+srv.URL+`"}`)
	var hosts []string
	for _, e := range egressRows(t, reg) {
		hosts = append(hosts, e.host)
	}
	if strings.Join(hosts, ",") != "recent.example,127.0.0.1" {
		t.Fatalf("hosts after a new row: %v", hosts)
	}
}

func TestEgressLogRecordsWebSearchWithoutKey(t *testing.T) {
	pool := testdb.Pool(t)
	keys, err := crypto.Generate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sealed, _ := keys.Seal([]byte("secret-brave-key"), SearchKeyAAD)
	if _, err := pool.Exec(context.Background(), `INSERT INTO settings (key, value) VALUES ($1,$2)`,
		SearchKeySetting, base64.StdEncoding.EncodeToString(sealed)); err != nil {
		t.Fatal(err)
	}
	brave := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"web":{"results":[{"title":"A","url":"https://example.com/a"}]}}`))
	}))
	defer brave.Close()
	reg := NewRegistry(pool, keys)
	w := &WebTools{Registry: reg, SearchURL: brave.URL, SearchHTTP: brave.Client()}
	if out, isErr := call(t, w.search, `{"query":"recalls"}`); isErr || !strings.Contains(out, "https://example.com/a") {
		t.Fatalf("search: %v %q", isErr, out)
	}
	got := egressRows(t, reg)
	if len(got) != 1 || got[0].tool != "web_search" || got[0].outcome != "response" || got[0].status == nil || *got[0].status != 200 ||
		strings.Contains(got[0].url, "secret-brave-key") || strings.Contains(got[0].errText, "secret-brave-key") {
		t.Fatalf("search egress row: %+v", got)
	}
}
