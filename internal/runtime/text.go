package runtime

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/bl4ck3lk/arbeiterschaft/internal/llm"
)

// cutText makes s safe for a PostgreSQL text or jsonb column (valid UTF-8, no NUL) and cuts it
// to at most n bytes on a character boundary.
func cutText(s string, n int) (string, bool) {
	s = strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), "\uFFFD")
	if len(s) <= n {
		return s, false
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n], true
}

// clipText is cutText that marks a cut.
func clipText(s string, n int) string {
	out, cut := cutText(s, n)
	if cut {
		out += "\n[truncated]"
	}
	return out
}

// badArgsKey marks a call whose arguments PostgreSQL cannot store. callTool refuses such a call.
const badArgsKey = "__invalid_arguments"

// cleanCall makes a tool call storable. A NUL in the name is removed. Arguments that contain an escaped
// NUL (\u0000) cannot go into a jsonb column, and changing them would change what the call means,
// so they are replaced by a marker and the call is refused with an error the model can read.
func cleanCall(c llm.ToolCall) llm.ToolCall {
	c.Name, _ = cutText(c.Name, 200)
	if bytes.Contains(c.Args, []byte(`\u0000`)) || !utf8.Valid(c.Args) {
		c.Args = json.RawMessage(`{"` + badArgsKey + `":"the arguments contain a NUL character or invalid text"}`)
	}
	return c
}
