package runtime

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

// A cut inside a multi-byte character would make invalid UTF-8, which PostgreSQL refuses to store.
func TestClipTextKeepsValidUTF8(t *testing.T) {
	s := strings.Repeat("é", 6000) // two bytes each
	out := clipText(s, 8001)       // an odd limit lands inside a character
	if !utf8.ValidString(out) || len(out) > 8001+len("\n[truncated]") {
		t.Fatalf("valid=%v len=%d", utf8.ValidString(out), len(out))
	}
	if got := clipText("a\x00b\xffc", 100); got != "ab�c" {
		t.Fatalf("%q", got)
	}
	if got := clipText("short", 100); got != "short" {
		t.Fatalf("%q", got)
	}
}

func TestSkillPagesReassembleUTF8(t *testing.T) {
	text := strings.Repeat("語", (256<<10)/3)
	var got strings.Builder
	args := map[string]any{}
	for {
		page, failed, err := skillPage(text, args)
		if failed || err != nil || !utf8.ValidString(page) || len(page) > maxToolOutput {
			t.Fatalf("invalid page at %d: %v", got.Len(), err)
		}
		part, marker, more := strings.Cut(page, "\n[next offset: ")
		got.WriteString(part)
		if !more {
			break
		}
		var next int
		if _, err := fmt.Sscanf(marker, "%d]", &next); err != nil || part == "" || next != got.Len() {
			t.Fatalf("bad continuation at %d: %q", got.Len(), marker)
		}
		args["offset"] = float64(next)
	}
	if got.String() != text {
		t.Fatal("lost content between pages")
	}
	for _, bad := range []any{-1.0, 1.0, 2.5, float64(len(text) + 1), "3", nil} {
		if _, failed, _ := skillPage(text, map[string]any{"offset": bad}); !failed {
			t.Errorf("accepted invalid offset %v", bad)
		}
	}
}

func TestDelegateToolIsBoundedByTheTaskNotByTheToolTimeout(t *testing.T) {
	rt := New(nil, nil, false)
	if tool := rt.delegateTool("t", 1, 0, []string{"a"}); !tool.NoTimeout {
		t.Fatal("a delegation runs a whole agent and must not be cut off after the per-call timeout")
	}
}
