package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Step is one scripted model response.
type Step struct {
	Text      string
	ToolCalls []ToolCall
	Usage     *Usage // nil means "unavailable"
	Err       error  // returned instead of a response
	CutAfter  int    // if > 0, deliver this many text chunks then fail like a broken stream
	Delay     time.Duration
}

// Scripted is a deterministic model for tests and fixture apps. It streams
// its text in chunks through the same callback the real adapters use.
type Scripted struct {
	mu    sync.Mutex
	Steps []Step
	Calls []Request // every request received
}

// CallCount is the number of requests received so far. It is safe while a run is in progress.
func (s *Scripted) CallCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.Calls)
}

func (s *Scripted) Stream(ctx context.Context, req Request, onText func(string)) (*Response, error) {
	s.mu.Lock()
	s.Calls = append(s.Calls, req)
	var st Step
	if len(s.Steps) > 0 {
		st, s.Steps = s.Steps[0], s.Steps[1:]
	} else {
		st = Step{Text: "(script exhausted)"}
	}
	s.mu.Unlock()
	return runStep(ctx, st, onText)
}

func runStep(ctx context.Context, st Step, onText func(string)) (*Response, error) {
	if st.Err != nil {
		if st.Delay > 0 { // the failure arrives after the delay, like a provider that answers late
			select {
			case <-time.After(st.Delay):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return nil, st.Err
	}
	chunks := strings.SplitAfter(st.Text, " ")
	for i, c := range chunks {
		if st.Delay > 0 {
			select {
			case <-time.After(st.Delay):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if st.CutAfter > 0 && i >= st.CutAfter {
			return nil, &Error{Retryable: true, Kind: "stream", Msg: "scripted stream broke"}
		}
		if c != "" && onText != nil {
			onText(c)
		}
	}
	return &Response{Text: st.Text, ToolCalls: st.ToolCalls, Usage: st.Usage}, nil
}

// Echo is the fixture model used by a "scripted" connection. It echoes the
// last user message, and calls the first offered tool once.
type Echo struct{}

func (Echo) Stream(ctx context.Context, req Request, onText func(string)) (*Response, error) {
	last, sawTool := "", false
	for _, m := range req.Messages {
		if m.Role == "user" {
			last = m.Text
		}
		if m.Role == "tool" {
			sawTool = true
		}
	}
	if !sawTool {
		// "ask: <question>" makes the fixture model ask the owner. Otherwise it calls the
		// first assigned tool once, and skips the runtime's own tools.
		if q, ok := strings.CutPrefix(last, "ask:"); ok {
			for _, t := range req.Tools {
				if t.Name == "ask_owner" {
					args, _ := json.Marshal(map[string]string{"question": strings.TrimSpace(q)})
					return runStep(ctx, Step{ToolCalls: []ToolCall{{ID: "call_1", Name: "ask_owner", Args: args}}, Usage: &Usage{Input: 10, Output: 5}}, onText)
				}
			}
		}
		for _, t := range req.Tools {
			if t.Name != "ask_owner" && t.Name != "delegate" && t.Name != "load_skill" && t.Name != "load_skill_resource" {
				return runStep(ctx, Step{ToolCalls: []ToolCall{{ID: "call_1", Name: t.Name, Args: json.RawMessage(`{}`)}},
					Usage: &Usage{Input: 10, Output: 5}}, onText)
			}
		}
	}
	return runStep(ctx, Step{Text: fmt.Sprintf("scripted: %s", last), Usage: &Usage{Input: 10, Output: 5}, Delay: 40 * time.Millisecond}, onText)
}
