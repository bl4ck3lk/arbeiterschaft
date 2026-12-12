package api_test

import "testing"

func TestNonNumericRevisionIsNotFound(t *testing.T) {
	e := setup(t)
	if code, _ := e.call("GET", "/api/definitions/agent/main/revisions/abc", nil); code != 404 {
		t.Fatalf("got %d, want 404 with a body", code)
	}
}
