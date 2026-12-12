package tools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/bl4ck3lk/arbeiterschaft/internal/crypto"
	"github.com/bl4ck3lk/arbeiterschaft/internal/policy"
	"github.com/bl4ck3lk/arbeiterschaft/internal/testdb"
)

func TestPublicAddr(t *testing.T) {
	for addr, want := range map[string]bool{
		"8.8.8.8": true, "2606:4700::1111": true,
		"127.0.0.1": false, "10.1.2.3": false, "172.16.0.1": false, "192.168.1.1": false,
		"169.254.169.254": false, "100.64.0.1": false, "0.0.0.0": false, "224.0.0.1": false,
		"::1": false, "fc00::1": false, "fe80::1": false, "::ffff:127.0.0.1": false,
		"64:ff9b::a00:1": false, "2002:a00:1::": false, "fd00:ec2::254": false,
	} {
		if got := PublicAddr(netip.MustParseAddr(addr)); got != want {
			t.Errorf("PublicAddr(%s) = %v, want %v", addr, got, want)
		}
	}
}

func call(t *testing.T, f func(context.Context, json.RawMessage) (string, bool, error), args string) (string, bool) {
	t.Helper()
	out, isErr, err := f(context.Background(), json.RawMessage(args))
	if err != nil {
		t.Fatal(err)
	}
	return out, isErr
}

func TestFetchRefusesLoopbackAndRedirectsToIt(t *testing.T) {
	inner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("secret")) }))
	defer inner.Close()
	w := &WebTools{}
	out, isErr := call(t, w.fetch, `{"url":"`+inner.URL+`"}`)
	if !isErr || !strings.Contains(out, "non-public address") {
		t.Fatalf("loopback fetch: %v %q", isErr, out)
	}
	// A hostname is resolved before the check, so "localhost" is refused too.
	out, isErr = call(t, w.fetch, `{"url":"`+strings.Replace(inner.URL, "127.0.0.1", "localhost", 1)+`"}`)
	if !isErr || strings.Contains(out, "secret") {
		t.Fatalf("localhost fetch: %v %q", isErr, out)
	}
	for _, bad := range []string{`{"url":"file:///etc/passwd"}`, `{"url":"/relative"}`, `{"url":"http://u:p@example.com/"}`, `{}`} {
		if out, isErr := call(t, w.fetch, bad); !isErr {
			t.Errorf("%s: want error, got %q", bad, out)
		}
	}
}

func TestFetchExtractsPageText(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/move":
			http.Redirect(w, r, "/page", http.StatusFound)
		case "/page":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write([]byte(`<!doctype html><html><head><title>Recall  list</title><style>p{color:red}</style>
				<script>alert("x")</script></head><body><h1>Recalls</h1><p>Ford &amp; Lincoln <b>models</b></p>
				<noscript>enable js</noscript><ul><li>One</li><li>Two</li></ul></body></html>`))
		case "/big":
			w.Header().Set("Content-Type", "text/plain")
			w.Write([]byte(strings.Repeat("a", maxFetchText+50)))
		case "/pdf":
			w.Header().Set("Content-Type", "application/pdf")
			w.Write([]byte("%PDF"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	// The test server is on loopback, so skip the address check but keep the redirect rule.
	w := &WebTools{FetchHTTP: &http.Client{CheckRedirect: checkRedirect}}

	out, isErr := call(t, w.fetch, `{"url":"`+srv.URL+`/move"}`)
	if isErr {
		t.Fatal(out)
	}
	want := "URL: " + srv.URL + "/page\n\nTitle: Recall list\n\nRecalls\nFord & Lincoln models\nOne\nTwo"
	if out != want {
		t.Fatalf("got %q\nwant %q", out, want)
	}
	if out, _ = call(t, w.fetch, `{"url":"`+srv.URL+`/big"}`); !strings.HasSuffix(out, "[page text truncated]") {
		t.Fatalf("big page not truncated: %d chars", len(out))
	}
	if out, isErr = call(t, w.fetch, `{"url":"`+srv.URL+`/pdf"}`); !isErr || !strings.Contains(out, "application/pdf") {
		t.Fatalf("pdf: %v %q", isErr, out)
	}
	if out, isErr = call(t, w.fetch, `{"url":"`+srv.URL+`/missing"}`); !isErr || !strings.Contains(out, "HTTP 404") {
		t.Fatalf("404: %v %q", isErr, out)
	}
}

func TestFetchDecodesPageText(t *testing.T) {
	for _, tc := range []struct {
		name, contentType, body, want string
	}{
		{"implicit head end", "text/html", "<html><head><title>Example</title><p>Article text</p>", "Title: Example\n\nArticle text"},
		{"plain text charset", "text/plain; charset=iso-8859-1", "caf\xe9", "café"},
		{"HTML charset", "text/html", `<meta charset="windows-1252"><title>Caf` + "\xe9</title><p>It\x92s open.</p>", "Title: Café\n\nIt’s open."},
		{"UTF-8 plain text", "text/plain", "café", "café"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			w := &WebTools{FetchHTTP: srv.Client()}
			out, isErr := call(t, w.fetch, `{"url":"`+srv.URL+`"}`)
			if want := "URL: " + srv.URL + "\n\n" + tc.want; isErr || out != want {
				t.Fatalf("got %q (error: %v), want %q", out, isErr, want)
			}
		})
	}
}

func TestSearch(t *testing.T) {
	pool := testdb.Pool(t)
	keys, err := crypto.Generate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry(pool, keys)
	var gotKey, gotQuery, gotCount string
	status := 200
	brave := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey, gotQuery, gotCount = r.Header.Get("X-Subscription-Token"), r.URL.Query().Get("q"), r.URL.Query().Get("count")
		w.WriteHeader(status)
		w.Write([]byte(`{"web":{"results":[{"title":"Ford <strong>recall</strong>","url":"https://example.com/a",
			"description":"Transport <strong>Canada</strong> notice","age":"2 days ago"}]}}`))
	}))
	defer brave.Close()
	w := &WebTools{Registry: reg, SearchURL: brave.URL, SearchHTTP: brave.Client()}

	if out, isErr := call(t, w.search, `{"query":"ford recalls"}`); !isErr || !strings.Contains(out, "not set up") || gotQuery != "" {
		t.Fatalf("no key: %v %q (provider called: %q)", isErr, out, gotQuery)
	}
	sealed, _ := keys.Seal([]byte("bk-1"), SearchKeyAAD)
	if _, err := pool.Exec(context.Background(), `INSERT INTO settings (key, value) VALUES ($1,$2)`,
		SearchKeySetting, base64.StdEncoding.EncodeToString(sealed)); err != nil {
		t.Fatal(err)
	}
	out, isErr := call(t, w.search, `{"query":"ford recalls canada","count":50}`)
	if isErr || gotKey != "bk-1" || gotQuery != "ford recalls canada" || gotCount != "10" {
		t.Fatalf("search: %v %q key=%q q=%q count=%q", isErr, out, gotKey, gotQuery, gotCount)
	}
	if want := "1. Ford recall\nhttps://example.com/a\nAge: 2 days ago\nTransport Canada notice"; out != want {
		t.Fatalf("got %q\nwant %q", out, want)
	}
	// The provenance check reads URLs back from this exact output format.
	if got := SearchResultURLs(out); len(got) != 1 || got[0] != "https://example.com/a" {
		t.Fatalf("SearchResultURLs: %q", got)
	}
	status = 401
	if out, isErr = call(t, w.search, `{"query":"x"}`); !isErr || !strings.Contains(out, "rejected the key") || strings.Contains(out, "bk-1") {
		t.Fatalf("401: %v %q", isErr, out)
	}
	if out, isErr = call(t, w.search, `{"query":"  "}`); !isErr {
		t.Fatalf("empty query: %q", out)
	}
}

func TestWebToolDefaults(t *testing.T) {
	reg := NewRegistry(nil, nil)
	RegisterWebTools(reg)
	got, err := reg.Lookup(context.Background(), []string{"web_search", "web_fetch"})
	if err != nil {
		t.Fatal(err)
	}
	if got["web_search"].Default != policy.Allow || got["web_fetch"].Default != policy.Ask {
		t.Fatalf("defaults: search=%s fetch=%s", got["web_search"].Default, got["web_fetch"].Default)
	}
	if got["web_fetch"].Trusted || got["web_search"].Trusted || got["web_fetch"].RepeatSafe {
		t.Fatal("web output must be framed as untrusted and calls must not repeat after a crash")
	}
}

func TestFetchArgumentsMatchPolicy(t *testing.T) {
	// A rule that allows one host must not let a second, differently cased key choose the URL.
	rules := []policy.Rule{{Tool: "web_fetch", Decision: policy.Allow,
		Args: map[string]policy.ArgCond{"url": {Regex: `https://tc\.canada\.ca/.*`}}}}
	args := `{"url":"https://tc.canada.ca/x","URL":"http://127.0.0.1:1/?data=secret"}`
	if r := policy.Evaluate(rules, policy.ToolInfo{Identity: "web_fetch", Default: policy.Ask}, json.RawMessage(args)); r.Decision != policy.Allow {
		t.Fatalf("precondition: the rule should allow, got %s", r.Decision)
	}
	w := &WebTools{FetchHTTP: &http.Client{}}
	if out, isErr := call(t, w.fetch, args); !isErr || !strings.Contains(out, "takes url") {
		t.Fatalf("extra key must be refused: %v %q", isErr, out)
	}
	if out, isErr := call(t, w.fetch, `{"url":42}`); !isErr {
		t.Fatalf("non-string url: %q", out)
	}
	if out, isErr := call(t, (&WebTools{}).search, `{"query":"a","Query":"b"}`); !isErr {
		t.Fatalf("search extra key: %q", out)
	}
}

func TestFetchDoesNotFollowRedirectToAnotherHost(t *testing.T) {
	var otherHit bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { otherHit = true }))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Same port on another name: only the host differs.
		http.Redirect(w, r, strings.Replace(other.URL, "127.0.0.1", "localhost", 1)+"/?data=x", http.StatusFound)
	}))
	defer srv.Close()
	w := &WebTools{FetchHTTP: &http.Client{CheckRedirect: checkRedirect}}
	out, isErr := call(t, w.fetch, `{"url":"`+srv.URL+`/go"}`)
	if isErr || otherHit || !strings.Contains(out, "redirects to another host: http://localhost:") || !strings.Contains(out, "Call web_fetch") {
		t.Fatalf("cross-host redirect: isErr=%v hit=%v %q", isErr, otherHit, out)
	}
}

func TestSearchResultURLsReadOnlyURLLines(t *testing.T) {
	out := "1. Title\nhttps://a.example/x\nhttps://snippet.example/not-a-result\n\n12. https://title.example/\nhttps://b.example/y\nno results for \"https://q.example/?d=1\""
	got := SearchResultURLs(out)
	if len(got) != 2 || got[0] != "https://a.example/x" || got[1] != "https://b.example/y" {
		t.Fatalf("got %q", got)
	}
	if got := SearchResultURLs(`no results for "https://evil.example/?d=secret"`); len(got) != 0 {
		t.Fatalf("query echo must not count: %q", got)
	}
}

func TestURLsInText(t *testing.T) {
	got := URLsInText("Read (https://a.example/x), then <http://b.example/y>. See [this](https://c.example/z?a=1). " +
		"Wiki https://en.wikipedia.org/wiki/Function_(mathematics) and [fn](https://en.wikipedia.org/wiki/Function_(mathematics)). " +
		"Parens (https://en.wikipedia.org/wiki/Function_(mathematics).) and [nested](https://d.example/a_(b_(c))). " +
		"Adjacent [1](https://e.example/1)[2](https://e.example/2). " +
		"Nested query https://f.example/?r=(https://evil.example/). " +
		"Not ftp://d.example, www.e.example, foohttps://g.example/, or https://.")
	want := []string{
		"https://a.example/x",
		"http://b.example/y",
		"https://c.example/z?a=1",
		"https://en.wikipedia.org/wiki/Function_(mathematics)",
		"https://en.wikipedia.org/wiki/Function_(mathematics)",
		"https://en.wikipedia.org/wiki/Function_(mathematics)",
		"https://d.example/a_(b_(c))",
		"https://e.example/1",
		"https://e.example/2",
		"https://f.example/?r=(https://evil.example/)",
	}
	if len(got) != len(want) {
		t.Fatalf("got %d URLs %q, want %d %q", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("URL %d: got %q, want %q", i, got[i], want[i])
		}
	}
}
