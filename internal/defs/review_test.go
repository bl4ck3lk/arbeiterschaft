package defs

import "testing"

func TestResultSchemaRejectsTrailingTextAndAcceptsWholeFloats(t *testing.T) {
	intSchema := map[string]any{"type": "integer"}
	for _, ok := range []string{`3`, `3.0`, `3e2`} {
		if err := ValidateResult(intSchema, ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{`3.5`, `3 4`, `{"a":1} extra`, `3}`} {
		if err := ValidateResult(intSchema, bad); err == nil {
			t.Errorf("%q should be rejected", bad)
		}
	}
	obj := map[string]any{"type": "object"}
	if err := ValidateResult(obj, `{"a":1}{"b":2}`); err == nil {
		t.Error("two JSON values are not one result")
	}
}

func TestDelegateIsAReservedToolName(t *testing.T) {
	_, err := Validate("agent", "main", "---\ntools: [delegate]\n---\nx", map[string]bool{"main": true}, nil)
	if err == nil {
		t.Fatal("the name delegate belongs to the built-in delegation tool")
	}
}
