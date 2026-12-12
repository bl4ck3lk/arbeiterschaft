package defs

import (
	"context"
	"strings"
	"testing"
)

// A skill is advisory context. If a referenced one is gone, the agent still resolves without it.
func TestResolveSkipsAMissingSkill(t *testing.T) {
	pool := seed(t)
	ctx := context.Background()
	rev, _, _ := CurrentBody(ctx, pool, "agent", "main")
	if _, err := Save(ctx, pool, "agent", "main", "---\nskills: [cite]\n---\nBe brief.", "owner", rev); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE definitions SET name='cite-renamed' WHERE kind='skill' AND name='cite'`); err != nil {
		t.Fatal(err)
	}
	b, err := Resolve(ctx, pool, "main")
	if err != nil || !strings.Contains(b.System(), "Be brief.") || strings.Contains(b.System(), "Always cite.") {
		t.Fatalf("%q %v", b.System(), err)
	}
}
