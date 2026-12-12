package tools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/bl4ck3lk/arbeiterschaft/internal/llm"
	"github.com/bl4ck3lk/arbeiterschaft/internal/policy"
	"github.com/jackc/pgx/v5"
	"golang.org/x/net/html"
	"golang.org/x/net/html/charset"
)

const (
	// SearchKeySetting is the settings row that holds the sealed Brave Search key.
	SearchKeySetting = "search_key"
	// SearchKeyAAD binds the sealed key to its row.
	SearchKeyAAD = "settings.search_key"

	braveURL       = "https://api.search.brave.com/res/v1/web/search"
	maxFetchBody   = 2 << 20 // bytes read from a page
	maxFetchText   = 24000   // characters of page text returned; the runtime clips at 32 KiB
	maxRedirects   = 5
	defaultResults = 5
	maxResults     = 10
)

// WebTools holds the built-in web_search and web_fetch tools.
type WebTools struct {
	Registry   *Registry
	SearchURL  string       // empty: Brave Search
	SearchHTTP *http.Client // nil: llm.SafeClient
	FetchHTTP  *http.Client // nil: a client that reaches public addresses only
}

// RegisterWebTools adds web_search and web_fetch to r.
func RegisterWebTools(r *Registry) { (&WebTools{Registry: r}).Register() }

// Register adds both tools to the registry.
func (w *WebTools) Register() {
	w.Registry.Register(&Tool{
		Identity: "web_search",
		Description: "Searches the web with Brave Search and returns result titles, URLs and snippets. " +
			"Use it for current or external information. Call web_fetch to read a result page.",
		Schema: json.RawMessage(`{"type":"object","properties":{` +
			`"query":{"type":"string","description":"The search query"},` +
			`"count":{"type":"integer","minimum":1,"maximum":10,"description":"Number of results, default 5"}},` +
			`"required":["query"]}`),
		// Each search can cost money at the search provider and sends only the query there.
		Default: policy.Allow,
		Call:    w.search,
	})
	w.Registry.Register(&Tool{
		Identity: "web_fetch",
		Description: "Fetches one public web page over HTTP or HTTPS and returns its text. " +
			"Private, local and cloud metadata addresses are refused.",
		Schema: json.RawMessage(`{"type":"object","properties":{` +
			`"url":{"type":"string","description":"An absolute http or https URL"}},` +
			`"required":["url"]}`),
		// A fetched URL can carry task data to any server, so the owner approves each call
		// unless the agent definition has an allow rule.
		Default: policy.Ask,
		Call:    w.fetch,
	})
}

// SearchKey returns the stored search key, or "" when none is set.
func (r *Registry) SearchKey(ctx context.Context) (string, error) {
	var v string
	err := r.DB.QueryRow(ctx, `SELECT value FROM settings WHERE key=$1`, SearchKeySetting).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	sealed, err := base64.StdEncoding.DecodeString(v)
	if err == nil {
		var pt []byte
		if pt, err = r.Keys.Open(sealed, SearchKeyAAD); err == nil {
			return string(pt), nil
		}
	}
	return "", errors.New("the stored search key cannot be decrypted; re-enter it in Settings")
}

func (w *WebTools) search(ctx context.Context, args json.RawMessage) (string, bool, error) {
	var in struct {
		Query string
		Count int
	}
	a, ok := readArgs(args, "query", "count")
	if ok {
		ok = json.Unmarshal(a["query"], &in.Query) == nil
	}
	if c, has := a["count"]; ok && has {
		ok = json.Unmarshal(c, &in.Count) == nil
	}
	if !ok || strings.TrimSpace(in.Query) == "" {
		return "web_search takes query, a non-empty string, and an optional count", true, nil
	}
	if in.Count <= 0 {
		in.Count = defaultResults
	}
	in.Count = min(in.Count, maxResults)
	key, err := w.Registry.SearchKey(ctx)
	if err != nil {
		return err.Error(), true, nil
	}
	if key == "" {
		return "web search is not set up: the owner can add a Brave Search key in Settings", true, nil
	}
	base := w.SearchURL
	if base == "" {
		base = braveURL
	}
	q := url.Values{"q": {in.Query}, "count": {strconv.Itoa(in.Count)}}
	req, err := http.NewRequestWithContext(ctx, "GET", base+"?"+q.Encode(), nil)
	if err != nil {
		return "", false, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Subscription-Token", key)
	hc := w.SearchHTTP
	if hc == nil {
		hc = llm.SafeClient()
	}
	resp, err := w.logged(hc, "web_search").Do(req)
	if err != nil {
		return "web search request failed: " + err.Error(), true, nil
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == 401 || resp.StatusCode == 403:
		return "the search provider rejected the key: the owner can update it in Settings", true, nil
	case resp.StatusCode == 429:
		return "the search provider rate limit or quota was reached; try again later", true, nil
	case resp.StatusCode != 200:
		return fmt.Sprintf("the search provider returned HTTP %d", resp.StatusCode), true, nil
	}
	var out struct {
		Web struct {
			Results []struct {
				Title       string `json:"title"`
				URL         string `json:"url"`
				Description string `json:"description"`
				Age         string `json:"age"`
			} `json:"results"`
		} `json:"web"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxFetchBody)).Decode(&out); err != nil {
		return "the search provider sent a response that cannot be read", true, nil
	}
	if len(out.Web.Results) == 0 {
		return "no results for " + strconv.Quote(in.Query), false, nil
	}
	var b strings.Builder
	for i, r := range out.Web.Results {
		fmt.Fprintf(&b, "%d. %s\n%s\n", i+1, htmlText(r.Title), r.URL)
		if r.Age != "" {
			fmt.Fprintf(&b, "Age: %s\n", r.Age)
		}
		if d := htmlText(r.Description); d != "" {
			b.WriteString(d + "\n")
		}
		b.WriteString("\n")
	}
	return strings.TrimSpace(b.String()), false, nil
}

func (w *WebTools) fetch(ctx context.Context, args json.RawMessage) (string, bool, error) {
	var raw string
	a, ok := readArgs(args, "url")
	if !ok || json.Unmarshal(a["url"], &raw) != nil {
		return "web_fetch takes url, an absolute http or https URL", true, nil
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "web_fetch takes url, an absolute http or https URL", true, nil
	}
	if u.User != nil {
		return "URLs with a user name or password are not fetched", true, nil
	}
	req, err := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	if err != nil {
		return "web_fetch takes url, an absolute http or https URL", true, nil
	}
	req.Header.Set("Accept", "text/html,text/plain,application/xhtml+xml,application/json;q=0.9,*/*;q=0.5")
	req.Header.Set("User-Agent", "arbeiterschaft-web-fetch/1")
	hc := w.FetchHTTP
	if hc == nil {
		hc = PublicHTTPClient()
	}
	resp, err := w.logged(hc, "web_fetch").Do(req)
	if err != nil {
		return "fetch failed: " + err.Error(), true, nil
	}
	defer resp.Body.Close()
	final := resp.Request.URL.String()
	if resp.StatusCode >= 300 && resp.StatusCode <= 399 {
		if next, err := resp.Location(); err == nil {
			// Another host: the policy and any approval covered only the URL the agent asked for.
			return fmt.Sprintf("%s redirects to another host: %s\nCall web_fetch with that URL to follow it.", final, next), false, nil
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Sprintf("fetch of %s returned HTTP %d", final, resp.StatusCode), true, nil
	}
	contentType := resp.Header.Get("Content-Type")
	ct, params, _ := mime.ParseMediaType(contentType)
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFetchBody))
	if err != nil {
		return "fetch failed while reading the page: " + err.Error(), true, nil
	}
	isHTML := ct == "text/html" || ct == "application/xhtml+xml" || (ct == "" && looksHTML(body))
	decoder, _ := charset.Lookup(params["charset"])
	if isHTML {
		decoder, _, _ = charset.DetermineEncoding(body, contentType)
	}
	if decoder != nil {
		body, err = decoder.NewDecoder().Bytes(body)
		if err != nil {
			return "fetch failed while decoding the page: " + err.Error(), true, nil
		}
	}
	var text string
	switch {
	case isHTML:
		text = pageText(string(body))
	case strings.HasPrefix(ct, "text/") || ct == "application/json" || strings.HasSuffix(ct, "+json") ||
		ct == "application/xml" || strings.HasSuffix(ct, "+xml") || ct == "":
		text = strings.TrimSpace(string(body))
	default:
		return fmt.Sprintf("%s has content type %s, which web_fetch does not read", final, ct), true, nil
	}
	if r := []rune(text); len(r) > maxFetchText {
		text = string(r[:maxFetchText]) + "\n[page text truncated]"
	}
	return "URL: " + final + "\n\n" + text, false, nil
}

// readArgs decodes tool arguments the way the policy does, as an object with
// exact keys, and refuses any key outside allowed. Decoding into a struct would
// also match keys that differ in case, so a call could pass a rule on "url"
// and fetch the URL in "URL".
func readArgs(raw json.RawMessage, allowed ...string) (map[string]json.RawMessage, bool) {
	a := map[string]json.RawMessage{}
	if json.Unmarshal(raw, &a) != nil {
		return nil, false
	}
	for k := range a {
		known := false
		for _, x := range allowed {
			known = known || k == x
		}
		if !known {
			return nil, false
		}
	}
	return a, true
}

// PublicHTTPClient returns a client that connects only to public unicast
// addresses, checked after DNS resolution on every connection, including each
// redirect. It follows redirects on the same host only; a redirect to another
// host is returned as the response. It never uses a proxy from the environment.
func PublicHTTPClient() *http.Client {
	d := &net.Dialer{Control: func(_, address string, _ syscall.RawConn) error {
		h, _, err := net.SplitHostPort(address)
		if err != nil {
			return err
		}
		ip, err := netip.ParseAddr(h)
		if err != nil {
			return refusedAddr{fmt.Sprintf("connection to %s is not allowed", h)}
		}
		if !PublicAddr(ip) {
			return refusedAddr{fmt.Sprintf("connection to non-public address %s is not allowed", ip)}
		}
		return nil
	}}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	t.DialContext = d.DialContext
	return &http.Client{Transport: t, CheckRedirect: checkRedirect}
}

// checkRedirect follows at most maxRedirects redirects, on the same host only.
func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return errors.New("too many redirects")
	}
	if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
		return errors.New("redirect to a non-HTTP URL")
	}
	if req.URL.User != nil {
		return errors.New("redirect to a URL with a user name or password")
	}
	if !strings.EqualFold(req.URL.Hostname(), via[0].URL.Hostname()) {
		return http.ErrUseLastResponse
	}
	return nil
}

var nonPublic = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"), // carrier-grade NAT
	netip.MustParsePrefix("192.0.0.0/24"),  // IETF protocol assignments
	netip.MustParsePrefix("198.18.0.0/15"), // benchmarking
	netip.MustParsePrefix("64:ff9b::/96"),  // NAT64: can reach a private IPv4 address
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2002::/16"), // 6to4: embeds an IPv4 address
}

// PublicAddr reports whether web_fetch may connect to ip.
func PublicAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || llm.BlockedAddr(ip) {
		return false
	}
	for _, p := range nonPublic {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

func looksHTML(b []byte) bool {
	s := strings.ToLower(strings.TrimSpace(string(b[:min(len(b), 512)])))
	return strings.HasPrefix(s, "<!doctype html") || strings.HasPrefix(s, "<html")
}

var skipped = map[string]bool{"script": true, "style": true, "noscript": true, "svg": true, "template": true, "title": true, "iframe": true}
var blocks = map[string]bool{"p": true, "div": true, "br": true, "li": true, "tr": true, "h1": true, "h2": true, "h3": true,
	"h4": true, "h5": true, "h6": true, "section": true, "article": true, "header": true, "footer": true, "table": true,
	"ul": true, "ol": true, "pre": true, "blockquote": true, "td": true, "th": true}

// pageText extracts readable text from an HTML page: the title, then the body
// text with one line per block element.
func pageText(doc string) string {
	root, err := html.Parse(strings.NewReader(doc))
	if err != nil {
		return ""
	}
	var body strings.Builder
	var title string
	var visit func(*html.Node)
	visit = func(node *html.Node) {
		if node.Type == html.ElementNode {
			if node.Data == "head" {
				for child := node.FirstChild; child != nil; child = child.NextSibling {
					if child.Type == html.ElementNode && child.Data == "title" && child.FirstChild != nil {
						title = strings.Join(strings.Fields(child.FirstChild.Data), " ")
						break
					}
				}
				return
			}
			if skipped[node.Data] {
				return
			}
			if blocks[node.Data] {
				body.WriteByte('\n')
				defer body.WriteByte('\n')
			}
		}
		if node.Type == html.TextNode {
			body.WriteString(node.Data)
			body.WriteByte(' ')
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			visit(child)
		}
	}
	visit(root)
	out := collapse(body.String())
	if title != "" {
		return "Title: " + title + "\n\n" + out
	}
	return out
}

// htmlText turns a short HTML fragment, such as a search snippet, into plain text.
func htmlText(s string) string {
	return strings.Join(strings.Fields(pageText(s)), " ")
}

// collapse joins runs of spaces and drops empty lines.
func collapse(s string) string {
	var lines []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.Join(strings.Fields(l), " "); l != "" {
			lines = append(lines, l)
		}
	}
	return strings.Join(lines, "\n")
}

// SearchResultURLs returns the result URLs in web_search output: the line after
// each numbered title line. Only these lines count. The query never appears in
// them, so the agent cannot place task data in a URL this returns.
func SearchResultURLs(out string) []string {
	var urls []string
	lines := strings.Split(out, "\n")
	for i := 0; i+1 < len(lines); i++ {
		n := strings.IndexByte(lines[i], '.')
		if n <= 0 || !strings.HasPrefix(lines[i][n:], ". ") || strings.Trim(lines[i][:n], "0123456789") != "" {
			continue
		}
		if u := lines[i+1]; strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://") {
			urls = append(urls, u)
			i++
		}
	}
	return urls
}

// URLsInText returns the http and https URLs in text written by the owner,
// including Markdown link destinations and URLs with balanced parentheses.
// Trailing sentence punctuation is not part of a URL.
func URLsInText(text string) []string {
	var urls []string
	for i := 0; i < len(text); {
		loc := ownerURLStart.FindStringIndex(text[i:])
		if loc == nil {
			break
		}
		start := i + loc[0]
		schemeEnd := i + loc[1]
		if start > 0 && isAlphaNum(text[start-1]) {
			i = schemeEnd
			continue
		}
		end, depth := schemeEnd, 0
		for end < len(text) {
			r, size := utf8.DecodeRuneInString(text[end:])
			if unicode.IsSpace(r) || strings.ContainsRune(`<>[]{}"'`+"`", r) {
				break
			}
			if r == '(' {
				depth++
			} else if r == ')' {
				if depth == 0 {
					break
				}
				depth--
			}
			end += size
		}
		u := strings.TrimRight(text[start:end], ".,;:!?")
		if len(u) > schemeEnd-start {
			urls = append(urls, u)
		}
		i = end
	}
	return urls
}

func isAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

var ownerURLStart = regexp.MustCompile(`https?://`)
