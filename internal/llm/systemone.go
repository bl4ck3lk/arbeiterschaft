package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync/atomic"
	"time"
)

type systemone struct{ c Config }

func (s *systemone) Stream(ctx context.Context, req Request, onText func(string)) (*Response, error) {
	if len(req.Questions) == 0 {
		return nil, &Error{Kind: "bad_request", Msg: "systemone requires at least one question"}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var parts []string
	if sys := strings.TrimSpace(req.System); sys != "" {
		parts = append(parts, sys)
	}
	for _, m := range req.Messages {
		if m.Text != "" {
			parts = append(parts, m.Text)
		}
	}
	state := strings.Join(parts, "\n\n")

	body := map[string]any{
		"model":     req.Model,
		"state":     state,
		"questions": req.Questions,
	}
	hdr := map[string]string{}
	if s.c.Key != "" {
		hdr["Authorization"] = "Bearer " + s.c.Key
	}
	resp, err := post(ctx, cancel, s.c, s.c.BaseURL+"/v1/systemone", hdr, body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var idled atomic.Bool
	t := time.AfterFunc(s.c.IdleTimeout, func() { idled.Store(true); cancel() })
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	t.Stop()
	if err != nil {
		if idled.Load() {
			return nil, &Error{Retryable: true, Kind: "idle", Msg: "the provider sent no response in time"}
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &Error{Retryable: true, Kind: "stream", Msg: "reading response failed: " + err.Error()}
	}

	var parsed struct {
		Model   string          `json:"model,omitempty"`
		Answers json.RawMessage `json:"answers"`
		Usage   *struct {
			InputTokens      int `json:"input_tokens"`
			OutputTokens     int `json:"output_tokens"`
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, &Error{Kind: "bad_request", Msg: "systemone response is not valid JSON: " + err.Error()}
	}
	if parsed.Error != nil {
		return nil, &Error{Kind: "bad_request", Msg: parsed.Error.Message}
	}
	trimmedAnswers := bytes.TrimSpace(parsed.Answers)
	if len(trimmedAnswers) == 0 || trimmedAnswers[0] != '{' {
		return nil, &Error{Kind: "bad_request", Msg: "systemone response contained no answers"}
	}
	var ansCheck map[string]any
	if err := json.Unmarshal(trimmedAnswers, &ansCheck); err != nil {
		return nil, &Error{Kind: "bad_request", Msg: "systemone response answers is not a JSON object"}
	}

	out := &Response{}
	if parsed.Usage != nil {
		in := parsed.Usage.InputTokens
		outTok := parsed.Usage.OutputTokens
		if in == 0 && outTok == 0 {
			in = parsed.Usage.PromptTokens
			outTok = parsed.Usage.CompletionTokens
		}
		out.Usage = &Usage{Input: in, Output: outTok}
	}

	payload := map[string]any{"answers": json.RawMessage(trimmedAnswers)}
	if parsed.Model != "" {
		payload["model"] = parsed.Model
	}
	formatted, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return nil, err
	}
	out.Text = string(formatted)
	if onText != nil && out.Text != "" {
		onText(out.Text)
	}
	return out, nil
}
