package llm

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
)

type openai struct{ c Config }

func (o *openai) Stream(ctx context.Context, req Request, onText func(string)) (*Response, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var msgs []map[string]any
	if req.System != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": req.System})
	}
	for _, m := range req.Messages {
		switch m.Role {
		case "tool":
			msgs = append(msgs, map[string]any{"role": "tool", "tool_call_id": m.ToolCallID, "content": m.Text})
		case "assistant":
			am := map[string]any{"role": "assistant", "content": m.Text}
			if m.Text == "" {
				am["content"] = nil
			}
			var tcs []map[string]any
			for _, tc := range m.ToolCalls {
				tcs = append(tcs, map[string]any{"id": tc.ID, "type": "function",
					"function": map[string]any{"name": tc.Name, "arguments": string(tc.Args)}})
			}
			if tcs != nil {
				am["tool_calls"] = tcs
			}
			msgs = append(msgs, am)
		default:
			msgs = append(msgs, map[string]any{"role": "user", "content": m.Text})
		}
	}
	body := map[string]any{"model": req.Model, "messages": msgs, "stream": true,
		"stream_options": map[string]any{"include_usage": true}}
	if req.MaxTokens > 0 {
		body["max_tokens"] = req.MaxTokens
	}
	if len(req.Tools) > 0 {
		var tools []map[string]any
		for _, t := range req.Tools {
			tools = append(tools, map[string]any{"type": "function", "function": map[string]any{
				"name": t.Name, "description": t.Description, "parameters": json.RawMessage(t.Schema)}})
		}
		body["tools"] = tools
		if req.NoTools {
			body["tool_choice"] = "none"
		}
	}
	hdr := map[string]string{}
	if o.c.Key != "" {
		hdr["Authorization"] = "Bearer " + o.c.Key
	}
	resp, err := post(ctx, cancel, o.c, o.c.BaseURL+"/v1/chat/completions", hdr, body)
	var pe *Error
	if errors.As(err, &pe) && pe.Status == 400 && (strings.Contains(pe.Msg, "stream_options") || strings.Contains(pe.Msg, "include_usage")) {
		// Some servers reject the usage option. Ask once without it; the call then settles as estimated.
		delete(body, "stream_options")
		resp, err = post(ctx, cancel, o.c, o.c.BaseURL+"/v1/chat/completions", hdr, body)
	}
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	out := &Response{}
	type partial struct{ id, name, args string }
	parts := map[int]*partial{}
	var text strings.Builder
	finished := false
	err = readSSE(ctx, resp.Body, o.c.IdleTimeout, cancel, func(_, data string) error {
		if data == "[DONE]" {
			return errStop // a proxy may hold the body open after this
		}
		var ch struct {
			Choices []struct {
				Delta struct {
					Content   string `json:"content"`
					ToolCalls []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
				FinishReason *string `json:"finish_reason"`
			} `json:"choices"`
			Usage *struct {
				Prompt     int `json:"prompt_tokens"`
				Completion int `json:"completion_tokens"`
			} `json:"usage"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(data), &ch); err != nil {
			return &Error{Retryable: true, Kind: "stream", Msg: "bad event: " + err.Error()}
		}
		if ch.Error != nil {
			return &Error{Retryable: true, Kind: "server", Msg: ch.Error.Message}
		}
		if ch.Usage != nil {
			out.Usage = &Usage{Input: ch.Usage.Prompt, Output: ch.Usage.Completion}
		}
		for _, c := range ch.Choices {
			if c.Delta.Content != "" {
				text.WriteString(c.Delta.Content)
				if onText != nil {
					onText(c.Delta.Content)
				}
			}
			for _, tc := range c.Delta.ToolCalls {
				p := parts[tc.Index]
				if p == nil {
					p = &partial{}
					parts[tc.Index] = p
				}
				if tc.ID != "" {
					p.id = tc.ID
				}
				p.name += tc.Function.Name
				p.args += tc.Function.Arguments
			}
			if c.FinishReason != nil {
				finished = true
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !finished {
		return nil, truncated("no finish reason")
	}
	idx := make([]int, 0, len(parts))
	for i := range parts {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	for _, i := range idx {
		p := parts[i]
		args := p.args
		if args == "" {
			args = "{}"
		}
		if !json.Valid([]byte(args)) {
			return nil, truncated("tool call arguments are incomplete")
		}
		out.ToolCalls = append(out.ToolCalls, ToolCall{ID: p.id, Name: p.name, Args: json.RawMessage(args)})
	}
	out.Text = text.String()
	return out, nil
}
