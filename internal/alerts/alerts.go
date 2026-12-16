// Package alerts posts short operational alerts for the team, such as a
// campaign that is held back, to a chat channel. Pumble incoming webhooks are
// the only channel so far.
package alerts

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"
)

// Alerter sends an alert. Send does not block; errors are logged.
type Alerter interface {
	Send(text string)
}

// maxLen is Pumble's message length limit.
const maxLen = 10000

// Pumble posts alerts to a Pumble channel through an incoming webhook.
type Pumble struct {
	url    string
	prefix string
	hc     *http.Client
	log    *log.Logger
}

// NewPumble returns an alerter that posts to the given incoming-webhook URL.
// prefix, such as "[listmonk production]", starts every message.
func NewPumble(url, prefix string, lo *log.Logger) *Pumble {
	return &Pumble{url: url, prefix: strings.TrimSpace(prefix), hc: &http.Client{Timeout: 15 * time.Second}, log: lo}
}

// Send posts the alert in the background.
func (p *Pumble) Send(text string) {
	go func() {
		if err := p.Post(text); err != nil {
			p.log.Printf("error sending Pumble alert: %v", err)
		}
	}()
}

// Post posts the alert and waits for Pumble's answer.
func (p *Pumble) Post(text string) error {
	if p.prefix != "" {
		text = p.prefix + " " + text
	}
	if r := []rune(text); len(r) > maxLen {
		text = string(r[:maxLen-1]) + "…"
	}

	b, err := json.Marshal(map[string]string{"text": text})
	if err != nil {
		return err
	}
	resp, err := p.hc.Post(p.url, "application/json", bytes.NewReader(b))
	if err != nil {
		// The error can contain the webhook URL, which is a secret.
		return fmt.Errorf("request failed: %v", strings.ReplaceAll(err.Error(), p.url, "<webhook URL>"))
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 500))
		return fmt.Errorf("Pumble returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

// Log writes alerts to the log only. It is used when no channel is set up.
type Log struct {
	L *log.Logger
}

// Send logs the alert.
func (l Log) Send(text string) {
	l.L.Printf("alert (no alert channel set up): %s", text)
}
