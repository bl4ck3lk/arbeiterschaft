// Package mcp is a small client for MCP servers over streamable HTTP.
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// Client talks to one MCP endpoint. Each operation opens its own session,
// so the client keeps no state between calls.
type Client struct {
	URL   string
	Token string
	HTTP  *http.Client
	id    atomic.Int64
}

// ToolInfo describes one discovered tool.
type ToolInfo struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

type rpcResp struct {
	ID     json.RawMessage `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// rpc sends one JSON-RPC message. For requests it returns the matching result.
func (c *Client) rpc(ctx context.Context, session, method string, params any, notify bool) (json.RawMessage, string, error) {
	return c.rpcLimited(ctx, session, method, params, notify, maxResponse)
}

// Limits on what a server may make this app read and keep. A malicious or broken
// catalog must not be able to exhaust memory or the database.
const (
	maxResponse    = 8 << 20  // one reply
	maxCatalog     = 4 << 20  // all pages of tools/list together
	maxCatalogTool = 128      // tools kept per server
	maxDescription = 2 << 10  // bytes of a tool description
	maxSchema      = 16 << 10 // bytes of one input schema; a larger tool is dropped
	maxErrorText   = 200      // bytes of a server's error message kept anywhere
)

func (c *Client) rpcLimited(ctx context.Context, session, method string, params any, notify bool, limit int64) (json.RawMessage, string, error) {
	msg := map[string]any{"jsonrpc": "2.0", "method": method}
	var id int64
	if !notify {
		id = c.id.Add(1)
		msg["id"] = id
	}
	if params != nil {
		msg["params"] = params
	}
	b, _ := json.Marshal(msg)
	req, err := http.NewRequestWithContext(ctx, "POST", c.URL, bytes.NewReader(b))
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	if session != "" {
		req.Header.Set("Mcp-Session-Id", session)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("cannot reach the MCP server: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, "", fmt.Errorf("the MCP server answered HTTP %d", resp.StatusCode)
	}
	sess := resp.Header.Get("Mcp-Session-Id")
	if notify {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return nil, sess, nil
	}
	want := fmt.Sprint(id)
	handle := func(raw []byte) (json.RawMessage, bool, error) {
		var r rpcResp
		if json.Unmarshal(raw, &r) != nil || strings.TrimSpace(string(r.ID)) != want {
			return nil, false, nil // a notification or another message
		}
		if r.Error != nil {
			return nil, true, fmt.Errorf("MCP error %d: %s", r.Error.Code, clip(r.Error.Message, maxErrorText))
		}
		return r.Result, true, nil
	}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		sc := bufio.NewScanner(io.LimitReader(resp.Body, limit))
		sc.Buffer(make([]byte, 64<<10), int(min(limit, 8<<20)))
		var data []string
		flush := func() (json.RawMessage, bool, error) {
			defer func() { data = nil }()
			if len(data) == 0 {
				return nil, false, nil
			}
			return handle([]byte(strings.Join(data, "\n")))
		}
		for sc.Scan() {
			line := sc.Text()
			if line == "" {
				if res, ok, err := flush(); ok {
					return res, sess, err
				}
			} else if strings.HasPrefix(line, "data:") {
				data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
			}
		}
		if res, ok, err := flush(); ok {
			return res, sess, err
		}
		return nil, sess, errors.New("the MCP server closed the stream without an answer")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return nil, sess, err
	}
	if res, ok, err := handle(body); ok {
		return res, sess, err
	}
	var batch []json.RawMessage
	if json.Unmarshal(body, &batch) == nil {
		for _, m := range batch {
			if res, ok, err := handle(m); ok {
				return res, sess, err
			}
		}
	}
	return nil, sess, errors.New("the MCP server sent no matching answer")
}

func (c *Client) open(ctx context.Context) (string, error) {
	_, sess, err := c.rpc(ctx, "", "initialize", map[string]any{
		"protocolVersion": "2025-03-26", "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "arbeiterschaft", "version": "1"},
	}, false)
	if err != nil {
		return "", err
	}
	_, _, err = c.rpc(ctx, sess, "notifications/initialized", nil, true)
	return sess, err
}

// ListTools discovers the server's tools.
func (c *Client) ListTools(ctx context.Context) ([]ToolInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	sess, err := c.open(ctx)
	if err != nil {
		return nil, err
	}
	var all []ToolInfo
	cursor := ""
	remaining := int64(maxCatalog)
	for page := 0; page < 20 && remaining > 0; page++ {
		var params any
		if cursor != "" {
			params = map[string]any{"cursor": cursor}
		}
		res, _, err := c.rpcLimited(ctx, sess, "tools/list", params, false, remaining)
		if err != nil {
			return nil, err
		}
		remaining -= int64(len(res))
		var out struct {
			Tools      []ToolInfo `json:"tools"`
			NextCursor string     `json:"nextCursor"`
		}
		if err := json.Unmarshal(res, &out); err != nil {
			return nil, err
		}
		for _, t := range out.Tools {
			if len(all) >= maxCatalogTool {
				return nil, errIncomplete
			}
			if len(t.InputSchema) > maxSchema {
				continue // a schema this large cannot be offered to a model
			}
			t.Description = clip(t.Description, maxDescription)
			all = append(all, t)
		}
		if out.NextCursor == "" {
			return all, nil
		}
		cursor = out.NextCursor
	}
	// A page limit or size limit ended the loop with more pages left. A partial list would replace
	// the cached tools, so discovery fails and the cache stays.
	return nil, errIncomplete
}

var errIncomplete = errors.New("the server lists more tools than this app reads, so the list would be incomplete")

// clip cuts s to at most n bytes on a character boundary.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// CallTool runs one tool. isError is the tool's own error flag.
func (c *Client) CallTool(ctx context.Context, name string, args json.RawMessage) (text string, isError bool, err error) {
	sess, err := c.open(ctx)
	if err != nil {
		return "", false, err
	}
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	res, _, err := c.rpc(ctx, sess, "tools/call", map[string]any{"name": name, "arguments": args}, false)
	if err != nil {
		return "", false, err
	}
	var out struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return "", false, err
	}
	var parts []string
	for _, p := range out.Content {
		if p.Type == "text" {
			parts = append(parts, p.Text)
		} else {
			parts = append(parts, "["+p.Type+" content omitted]")
		}
	}
	return strings.Join(parts, "\n"), out.IsError, nil
}
