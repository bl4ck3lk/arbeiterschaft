// Package runtime runs tasks, streams live output and records results.
package runtime

import (
	"strings"
	"sync"
)

// Msg is a notification for event-stream subscribers.
type Msg struct {
	Kind    string // delta | saved | end
	Attempt int64
	Text    string
}

// Hub fans out live (unsaved) text and "something was saved" signals.
// Saved events always come from PostgreSQL; the hub only says when to look.
type Hub struct {
	mu   sync.Mutex
	subs map[string]map[chan Msg]struct{}
	live map[string]map[int64]*strings.Builder
}

func NewHub() *Hub {
	return &Hub{subs: map[string]map[chan Msg]struct{}{}, live: map[string]map[int64]*strings.Builder{}}
}

// Subscribe registers a subscriber and returns the live text accumulated so
// far, so a reload shows text for a call still in progress.
func (h *Hub) Subscribe(task string) (ch chan Msg, snapshot map[int64]string, cancel func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	ch = make(chan Msg, 256)
	if h.subs[task] == nil {
		h.subs[task] = map[chan Msg]struct{}{}
	}
	h.subs[task][ch] = struct{}{}
	snapshot = map[int64]string{}
	for a, b := range h.live[task] {
		snapshot[a] = b.String()
	}
	return ch, snapshot, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if _, ok := h.subs[task][ch]; ok {
			delete(h.subs[task], ch)
			close(ch)
		}
	}
}

func (h *Hub) send(task string, m Msg) {
	for ch := range h.subs[task] {
		select {
		case ch <- m:
		default:
			// A slow subscriber would miss text. Close it; the browser reconnects
			// and receives a fresh snapshot.
			delete(h.subs[task], ch)
			close(ch)
		}
	}
}

// Delta publishes live text. It is not saved.
func (h *Hub) Delta(task string, attempt int64, text string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.live[task] == nil {
		h.live[task] = map[int64]*strings.Builder{}
	}
	if h.live[task][attempt] == nil {
		h.live[task][attempt] = &strings.Builder{}
	}
	h.live[task][attempt].WriteString(text)
	h.send(task, Msg{Kind: "delta", Attempt: attempt, Text: text})
}

// EndLive drops the live text of an attempt whose call has ended.
func (h *Hub) EndLive(task string, attempt int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.live[task], attempt)
	h.send(task, Msg{Kind: "end", Attempt: attempt})
}

// Saved tells subscribers to read new events from the database.
func (h *Hub) Saved(task string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.send(task, Msg{Kind: "saved"})
}
