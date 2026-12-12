package mcp

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"

	"github.com/bl4ck3lk/arbeiterschaft/internal/llm"
)

// NewHTTPClient returns the HTTP client for one MCP server URL.
//
// It differs from the model-provider client in two ways. It never follows a
// redirect, because a public server could send the request on to an internal
// one. And loopback is reachable only when the owner wrote a loopback address or
// "localhost" in the URL: a public-looking hostname that resolves (or later
// re-resolves) to 127.0.0.1 is refused. Private networks stay allowed, because
// MCP servers often run next to the app (Compose service names, a LAN host).
func NewHTTPClient(rawURL string) *http.Client {
	host := ""
	if u, err := url.Parse(rawURL); err == nil {
		host = u.Hostname()
	}
	d := &net.Dialer{Control: func(_, address string, _ syscall.RawConn) error {
		h, _, err := net.SplitHostPort(address)
		if err != nil {
			return err
		}
		ip, err := netip.ParseAddr(h)
		if err != nil {
			return nil
		}
		return DialAllowed(host, ip)
	}}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil // a proxy would receive the dial instead of the real target
	t.DialContext = d.DialContext
	return &http.Client{
		Transport:     t,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// DialAllowed decides whether a connection for the configured host may go to ip.
func DialAllowed(configuredHost string, ip netip.Addr) error {
	ip = ip.Unmap()
	if llm.BlockedAddr(ip) {
		return fmt.Errorf("connection to blocked address %s is not allowed", ip)
	}
	if ip.IsLoopback() && !loopbackHost(configuredHost) {
		return fmt.Errorf("%q resolves to a loopback address; write 127.0.0.1 or localhost in the URL if that is intended", configuredHost)
	}
	return nil
}

func loopbackHost(h string) bool {
	h = strings.ToLower(strings.TrimSuffix(h, "."))
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	ip, err := netip.ParseAddr(strings.Trim(h, "[]"))
	return err == nil && ip.Unmap().IsLoopback()
}
