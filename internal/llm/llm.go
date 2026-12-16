// Package llm is a small client for OpenAI-compatible chat completion APIs,
// such as OpenRouter or OpenAI itself. It is shared by the features that
// need an AI model, so a provider, key or timeout is set up in one place.
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// DefaultBaseURL is OpenRouter's OpenAI-compatible API.
const DefaultBaseURL = "https://openrouter.ai/api/v1"

// Chatter sends a chat request and returns the model's reply. Features
// depend on this interface so they can be tested without a real API.
type Chatter interface {
	Chat(ctx context.Context, r Request) (string, error)
}

// Config configures a Client.
type Config struct {
	// BaseURL of the API, without the trailing /chat/completions.
	BaseURL string

	APIKey  string
	Timeout time.Duration
}

// Message is one chat message.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Request is a chat completion request.
type Request struct {
	Model    string
	Messages []Message

	// Optional. Left out of the request when nil or zero, since some models
	// only accept their defaults.
	Temperature *float64
	MaxTokens   int

	// JSON asks the model to reply with a JSON object.
	JSON bool

	// Reasoning sets the model's thinking step, where the API supports it
	// (OpenRouter's reasoning parameter): ReasoningOff, ReasoningOn, or an
	// effort level, ReasoningLow, ReasoningMedium or ReasoningHigh. Empty
	// leaves the model's default.
	Reasoning string
}

// ErrEmptyReply is returned when the model's reply has no text, for example
// when it spent its whole output limit on thinking.
var ErrEmptyReply = errors.New("the AI model returned an empty reply")

// Reasoning settings.
const (
	ReasoningOff    = "off"
	ReasoningOn     = "on"
	ReasoningLow    = "low"
	ReasoningMedium = "medium"
	ReasoningHigh   = "high"
)

// StatusError is returned when the API answers with an HTTP error.
type StatusError struct {
	Code int
	Body string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("AI API returned HTTP %d: %s", e.Code, e.Body)
}

// Temporary reports whether retrying the request later may succeed.
func (e *StatusError) Temporary() bool {
	return e.Code == http.StatusTooManyRequests || e.Code >= 500
}

// Client talks to an OpenAI-compatible chat completions endpoint.
type Client struct {
	cfg Config
	hc  *http.Client
}

// New returns a client. It fails when no API key is set.
func New(cfg Config) (*Client, error) {
	if strings.TrimSpace(cfg.APIKey) == "" {
		return nil, errors.New("no AI API key is set")
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = DefaultBaseURL
	}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	if cfg.Timeout <= 0 {
		cfg.Timeout = 10 * time.Minute
	}

	return &Client{cfg: cfg, hc: &http.Client{Timeout: cfg.Timeout}}, nil
}

type chatReq struct {
	Model          string          `json:"model"`
	Messages       []Message       `json:"messages"`
	Temperature    *float64        `json:"temperature,omitempty"`
	MaxTokens      int             `json:"max_tokens,omitempty"`
	ResponseFormat *responseFormat `json:"response_format,omitempty"`
	Reasoning      *reasoning      `json:"reasoning,omitempty"`
}

type reasoning struct {
	Enabled *bool  `json:"enabled,omitempty"`
	Effort  string `json:"effort,omitempty"`
}

func reasoningParam(s string) *reasoning {
	on, off := true, false
	switch s {
	case ReasoningOn:
		return &reasoning{Enabled: &on}
	case ReasoningOff:
		return &reasoning{Enabled: &off}
	case ReasoningLow, ReasoningMedium, ReasoningHigh:
		return &reasoning{Effort: s}
	}
	return nil
}

type responseFormat struct {
	Type string `json:"type"`
}

type chatResp struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// Chat sends the request and returns the text of the first choice.
func (c *Client) Chat(ctx context.Context, r Request) (string, error) {
	body := chatReq{
		Model:       r.Model,
		Messages:    r.Messages,
		Temperature: r.Temperature,
		MaxTokens:   r.MaxTokens,
	}
	if r.JSON {
		body.ResponseFormat = &responseFormat{Type: "json_object"}
	}
	body.Reasoning = reasoningParam(r.Reasoning)

	b, err := json.Marshal(body)
	if err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.BaseURL+"/chat/completions", bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)

	resp, err := c.hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("error calling the AI API: %w", err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return "", fmt.Errorf("error reading the AI API response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return "", &StatusError{Code: resp.StatusCode, Body: errorMessage(raw)}
	}

	var out chatResp
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("error parsing the AI API response: %w", err)
	}
	if out.Error != nil && out.Error.Message != "" {
		return "", fmt.Errorf("AI API error: %s", out.Error.Message)
	}
	if len(out.Choices) == 0 {
		return "", errors.New("the AI API returned no choices")
	}

	text := strings.TrimSpace(out.Choices[0].Message.Content)
	if text == "" {
		return "", fmt.Errorf("%w (finish reason: %q)", ErrEmptyReply, out.Choices[0].FinishReason)
	}

	return text, nil
}

func trim(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

// errorMessage returns the message of an API error reply such as
// {"error": {"message": "..."}}, leaving out other fields (some APIs include
// account IDs), or the start of the reply when it has no message.
func errorMessage(raw []byte) string {
	var e struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &e) == nil && e.Error.Message != "" {
		return trim(e.Error.Message, 500)
	}
	return trim(string(raw), 500)
}
