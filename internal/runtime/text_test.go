package runtime

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCutTextKeepsCharactersWholeAndDropsNUL(t *testing.T) {
	in := strings.Repeat("界", 11000) // 33000 bytes
	out := clipText(in, 32*1024)
	if !utf8.ValidString(out) || !strings.HasSuffix(out, "[truncated]") {
		t.Fatalf("invalid or unmarked cut: valid=%v", utf8.ValidString(out))
	}
	if got, cut := cutText("a\x00b\xff", 100); got != "ab\uFFFD" || cut {
		t.Fatalf("%q %v", got, cut)
	}
	if got, _ := cutText("界界", 4); got != "界" {
		t.Fatalf("%q", got)
	}
}
