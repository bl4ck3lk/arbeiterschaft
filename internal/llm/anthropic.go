package llm

import (
	"context"
	"encoding/json"
	"strings"
)

type anthropic struct{ c Config }

func (a *anthropic) Stream(ctx context.Context, req Request, onText func(string)) (*Response, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var msgs []map[string]any
	for _, m := range req.Messages {
		switch m.Role {
		case "tool":
			msgs = append(msgs, map[string]any{"role": "user", "content": []map[string]any{
				{"type": "tool_result", "tool_use_id": m.ToolCallID, "content": m.Text}}})
		case "assistant":
			var blocks []map[string]any
			if m.Text != "" {
				blocks = append(blocks, map[string]any{"type": "text", "text": m.Text})
			}
			for _, tc := range m.ToolCalls {
				blocks = append(blocks, map[string]any{"type": "tool_use", "id": tc.ID, "name": tc.Name, "input": json.RawMessage(tc.Args)})
			}
			msgs = append(msgs, map[string]any{"role": "assistant", "content": blocks})
		default:
			msgs = append(msgs, map[string]any{"role": "user", "content": m.Text})
		}
	}
	max := req.MaxTokens
	if max == 0 {
		max = 4096
	}
	body := map[string]any{"model": req.Model, "max_tokens": max, "messages": msgs, "stream": true}
	if req.System != "" {
		body["system"] = req.System
	}
	if len(req.Tools) > 0 {
		var tools []map[string]any
		for _, t := range req.Tools {
			tools = append(tools, map[string]any{"name": t.Name, "description": t.Description, "input_schema": json.RawMessage(t.Schema)})
		}
		body["tools"] = tools
		if req.NoTools {
			body["tool_choice"] = map[string]any{"type": "none"}
		}
	}
	hdr := map[string]string{"anthropic-version": "2023-06-01"}
	if a.c.Key != "" {
		hdr["x-api-key"] = a.c.Key
	}
	resp, err := post(ctx, cancel, a.c, a.c.BaseURL+"/v1/messages", hdr, body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	out := &Response{}
	type block struct {
		id, name string
		args     strings.Builder
		tool     bool
	}
	blocks := map[int]*block{}
	var order []int
	var text strings.Builder
	var in, outTok int
	haveIn, haveOut, stopped := false, false, false
	err = readSSE(ctx, resp.Body, a.c.IdleTimeout, cancel, func(ev, data string) error {
		var e struct {
			Index        int `json:"index"`
			ContentBlock struct {
				Type string `json:"type"`
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"content_block"`
			Delta struct {
				Type        string `json:"type"`
				Text        string `json:"text"`
				PartialJSON string `json:"partial_json"`
			} `json:"delta"`
			Message struct {
				Usage *struct {
					Input int `json:"input_tokens"`
				} `json:"usage"`
			} `json:"message"`
			Usage *struct {
				Output int `json:"output_tokens"`
			} `json:"usage"`
			Error struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(data), &e); err != nil {
			return &Error{Retryable: true, Kind: "stream", Msg: "bad event: " + err.Error()}
		}
		switch ev {
		case "message_start":
			if e.Message.Usage != nil {
				in, haveIn = e.Message.Usage.Input, true
			}
		case "content_block_start":
			b := &block{id: e.ContentBlock.ID, name: e.ContentBlock.Name, tool: e.ContentBlock.Type == "tool_use"}
			blocks[e.Index] = b
			order = append(order, e.Index)
		case "content_block_delta":
			b := blocks[e.Index]
			if b == nil {
				return &Error{Retryable: true, Kind: "stream", Msg: "delta for unknown block"}
			}
			if e.Delta.Type == "text_delta" {
				text.WriteString(e.Delta.Text)
				if onText != nil {
					onText(e.Delta.Text)
				}
			} else if e.Delta.Type == "input_json_delta" {
				b.args.WriteString(e.Delta.PartialJSON)
			}
		case "message_delta":
			if e.Usage != nil {
				outTok, haveOut = e.Usage.Output, true
			}
		case "message_stop":
			stopped = true
			return errStop
		case "error":
			retry := e.Error.Type == "overloaded_error" || e.Error.Type == "api_error" || e.Error.Type == "rate_limit_error"
			return &Error{Retryable: retry, Kind: "server", Msg: e.Error.Type + ": " + e.Error.Message}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !stopped {
		return nil, truncated("no message_stop")
	}
	for _, i := range order {
		b := blocks[i]
		if !b.tool {
			continue
		}
		args := b.args.String()
		if args == "" {
			args = "{}"
		}
		if !json.Valid([]byte(args)) {
			return nil, truncated("tool call arguments are incomplete")
		}
		out.ToolCalls = append(out.ToolCalls, ToolCall{ID: b.id, Name: b.name, Args: json.RawMessage(args)})
	}
	out.Text = text.String()
	if haveIn || haveOut {
		out.Usage = &Usage{Input: in, Output: outTok}
	}
	return out, nil
}
