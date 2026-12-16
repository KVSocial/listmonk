package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestChatRequestAndErrors(t *testing.T) {
	var got map[string]any
	fail := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer k" {
			t.Errorf("auth = %q", r.Header.Get("Authorization"))
		}
		got = map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&got)
		if fail {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"message":"bad model","code":400},"user_id":"org_secret"}`)
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"hi"},"finish_reason":"stop"}]}`)
	}))
	defer srv.Close()

	c, err := New(Config{BaseURL: srv.URL, APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		setting, want string
	}{{"", "<nil>"}, {ReasoningOff, `{"enabled":false}`}, {ReasoningOn, `{"enabled":true}`}, {ReasoningLow, `{"effort":"low"}`}} {
		if out, err := c.Chat(context.Background(), Request{Model: "m", Reasoning: tc.setting}); err != nil || out != "hi" {
			t.Fatalf("Chat = %q, %v", out, err)
		}
		r := "<nil>"
		if v, ok := got["reasoning"]; ok {
			b, _ := json.Marshal(v)
			r = string(b)
		}
		if r != tc.want {
			t.Errorf("reasoning %q sent as %s, want %s", tc.setting, r, tc.want)
		}
	}

	// Errors carry the API's message only, not other fields such as account IDs.
	fail = true
	_, err = c.Chat(context.Background(), Request{Model: "m"})
	if err == nil || !strings.Contains(err.Error(), "bad model") || strings.Contains(err.Error(), "org_secret") {
		t.Fatalf("err = %v", err)
	}
}
