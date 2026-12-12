package llm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSystemOneSuccess(t *testing.T) {
	var gotPath, gotAuth string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decode body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{
			"model": "typesafe/jev-1.14",
			"answers": {
				"route": {"type": "choice", "choice": "billing", "confidence": 0.98, "probabilities": {"billing": 0.98, "technical": 0.02}},
				"urgency": {"type": "score", "score": 2.4, "confidence": 0.9},
				"refund": {"type": "noul", "noul": 0.95}
			},
			"usage": {"input_tokens": 115, "output_tokens": 0}
		}`))
	}))
	defer srv.Close()

	c, err := New(Config{Format: "systemone", BaseURL: srv.URL, Key: "or-key", HTTP: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	var streamed strings.Builder
	resp, err := c.Stream(context.Background(), Request{
		Model:    "typesafe/jev-1.14",
		System:   "Policy context",
		Messages: []Message{{Role: "user", Text: "I was charged twice"}},
		Questions: map[string]Question{
			"route":   {Type: "choice", Instructions: "Pick team", Criteria: map[string]string{"billing": "payments", "technical": "bugs"}},
			"urgency": {Type: "score", Instructions: "Rate urgency", Criteria: []string{"low", "medium", "high"}},
			"refund":  {Type: "noul", Instructions: "Refund requested?"},
		},
	}, func(s string) { streamed.WriteString(s) })
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/v1/systemone" {
		t.Fatalf("path = %q, want /v1/systemone", gotPath)
	}
	if gotAuth != "Bearer or-key" {
		t.Fatalf("auth = %q", gotAuth)
	}
	if gotBody["model"] != "typesafe/jev-1.14" {
		t.Fatalf("model = %v", gotBody["model"])
	}
	if gotBody["state"] != "Policy context\n\nI was charged twice" {
		t.Fatalf("state = %q", gotBody["state"])
	}
	if resp.Usage == nil || resp.Usage.Input != 115 || resp.Usage.Output != 0 {
		t.Fatalf("usage = %+v", resp.Usage)
	}
	if streamed.String() != resp.Text {
		t.Fatalf("streamed text mismatch")
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(resp.Text), &out); err != nil {
		t.Fatalf("output not JSON: %v", err)
	}
	answers := out["answers"].(map[string]any)
	if answers["route"].(map[string]any)["choice"] != "billing" {
		t.Fatalf("unexpected route answer: %v", answers["route"])
	}
}

func TestSystemOneWithoutSystem(t *testing.T) {
	var gotState string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		json.NewDecoder(r.Body).Decode(&b)
		gotState, _ = b["state"].(string)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"answers":{"ok":{"type":"noul","noul":0.99}},"usage":{"prompt_tokens":10,"completion_tokens":1}}`))
	}))
	defer srv.Close()

	c, err := New(Config{Format: "systemone", BaseURL: srv.URL, HTTP: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Stream(context.Background(), Request{
		Model:     "typesafe/jev-1.14",
		Messages:  []Message{{Role: "user", Text: "raw state only"}},
		Questions: map[string]Question{"ok": {Type: "noul", Instructions: "ok?"}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if gotState != "raw state only" {
		t.Fatalf("state = %q, want %q", gotState, "raw state only")
	}
	if resp.Usage == nil || resp.Usage.Input != 10 || resp.Usage.Output != 1 {
		t.Fatalf("usage = %+v", resp.Usage)
	}
}

func TestSystemOneErrors(t *testing.T) {
	c, err := New(Config{Format: "systemone", BaseURL: "http://127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Stream(context.Background(), Request{Model: "jev"}, nil); err == nil {
		t.Fatal("expected error when Questions is empty")
	}

	for _, tc := range []struct {
		name      string
		status    int
		body      string
		wantKind  string
		retryable bool
	}{
		{"auth", 401, `{"error":"unauthorized"}`, "auth", false},
		{"rate_limit", 429, `{"error":"slow down"}`, "rate_limit", true},
		{"server", 500, `boom`, "server", true},
		{"missing_answers", 200, `{"model":"jev"}`, "bad_request", false},
		{"error_field", 200, `{"error":{"message":"invalid schema"}}`, "bad_request", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			cl, _ := New(Config{Format: "systemone", BaseURL: srv.URL, HTTP: srv.Client()})
			_, err := cl.Stream(context.Background(), Request{
				Model:     "jev",
				Messages:  []Message{{Role: "user", Text: "x"}},
				Questions: map[string]Question{"q": {Type: "noul", Instructions: "y?"}},
			}, nil)
			var le *Error
			if !errors.As(err, &le) {
				t.Fatalf("got err %v, want *Error", err)
			}
			if le.Kind != tc.wantKind || le.Retryable != tc.retryable {
				t.Fatalf("got kind=%q retryable=%v, want kind=%q retryable=%v", le.Kind, le.Retryable, tc.wantKind, tc.retryable)
			}
		})
	}
}
