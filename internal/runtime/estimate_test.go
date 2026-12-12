package runtime

import (
	"strings"
	"testing"

	"github.com/bl4ck3lk/arbeiterschaft/internal/llm"
)

// With no earlier figure the bound is one token per byte. With one, it is that figure plus one token per new byte.
func TestEstimateIsAnUpperBound(t *testing.T) {
	msgs := []llm.Message{{Role: "user", Text: strings.Repeat("x", 3000)}}
	b := requestBytes("sys", msgs, nil)
	if got := estimate(nil, "sys", msgs, nil); got < int64(b)+maxOutput {
		t.Fatalf("no prior: %d is below one token per byte", got)
	}
	prev := &priorCall{bytes: b, input: 900}
	more := append(msgs, llm.Message{Role: "assistant", Text: strings.Repeat("y", 100)})
	want := int64(900 + (requestBytes("sys", more, nil) - b) + requestOverhead + maxOutput)
	if got := estimate(prev, "sys", more, nil); got != want {
		t.Fatalf("with prior: got %d, want %d", got, want)
	}
}
