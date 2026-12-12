package llm

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Some OpenAI-compatible servers reject stream_options. The adapter asks once more without it.
func TestOpenAIRetriesWithoutUsageOption(t *testing.T) {
	var withOpt, withoutOpt int
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		json.Unmarshal(b, &body)
		if _, ok := body["stream_options"]; ok {
			withOpt++
			w.WriteHeader(400)
			fmt.Fprint(w, `{"error":"unknown field stream_options"}`)
			return
		}
		withoutOpt++
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer s.Close()
	r, _, err := run(t, "openai", s)
	if err != nil || r.Text != "hi" || withOpt != 1 || withoutOpt != 1 {
		t.Fatalf("err=%v text=%q with=%d without=%d", err, r.Text, withOpt, withoutOpt)
	}
	if r.Usage != nil {
		t.Fatal("no usage was reported, so none may be invented")
	}
}

func TestOtherBadRequestsAreNotRetried(t *testing.T) {
	var n int
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		w.WriteHeader(400)
		fmt.Fprint(w, `{"error":"model not found"}`)
	}))
	defer s.Close()
	if _, _, err := run(t, "openai", s); err == nil || n != 1 {
		t.Fatalf("err=%v calls=%d", err, n)
	}
}
