package alerts

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPumblePost(t *testing.T) {
	var got map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("content type = %q", r.Header.Get("Content-Type"))
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		_, _ = io.WriteString(w, "ok")
	}))
	defer srv.Close()

	p := NewPumble(srv.URL, "[listmonk test]", log.New(io.Discard, "", 0))
	if err := p.Post("Campaign held"); err != nil {
		t.Fatal(err)
	}
	if got["text"] != "[listmonk test] Campaign held" {
		t.Errorf("text = %q", got["text"])
	}

	// Long messages are cut to Pumble's limit.
	if err := p.Post(strings.Repeat("x", 20000)); err != nil {
		t.Fatal(err)
	}
	if n := len([]rune(got["text"])); n != maxLen {
		t.Errorf("long message has %d characters, want %d", n, maxLen)
	}
}

func TestPumbleErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"code":404100}`)
	}))
	defer srv.Close()

	err := NewPumble(srv.URL, "", log.New(io.Discard, "", 0)).Post("hi")
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v, want an HTTP 404 error", err)
	}

	// A failed request must not reveal the webhook URL.
	url := "http://127.0.0.1:1/workspaces/secret-code"
	err = NewPumble(url, "", log.New(io.Discard, "", 0)).Post("hi")
	if err == nil || strings.Contains(err.Error(), "secret-code") {
		t.Fatalf("err = %v, want an error without the URL", err)
	}
}
