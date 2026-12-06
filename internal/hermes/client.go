// Package hermes is the client for the Hermes API server, profile loker (docs.md 7).
package hermes

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// Config holds the server address and the loker profile's API_SERVER_KEY.
type Config struct {
	BaseURL string // e.g. LOKER_HERMES_URL, without /p/loker
	Key     string `json:"-"`
}

// Format keeps the key out of anything that prints a Config.
func (c Config) Format(f fmt.State, _ rune) {
	fmt.Fprintf(f, "hermes.Config{BaseURL:%q}", c.BaseURL)
}

// Client talks to one Hermes API server. It never logs.
type Client struct {
	url  string
	key  func() string // a func so that printing a Client cannot reveal the key
	http *http.Client
}

// New returns a Client. It has no timeout of its own: bound each call with its context.
func New(c Config) *Client {
	key := c.Key
	return &Client{
		url: strings.TrimRight(c.BaseURL, "/") + "/p/loker/v1/chat/completions",
		key: func() string { return key },
		// The key opens a shell on the host, so never follow a redirect with it.
		http: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
	}
}

// Message is one chat message.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Request is one chat turn.
type Request struct {
	SessionID      string // X-Hermes-Session-Id: the server supplies the history
	IdempotencyKey string // Idempotency-Key: a retry with the same payload does not run twice
	Messages       []Message
}

// ToolStep is one hermes.tool.progress event.
type ToolStep struct {
	Tool       string `json:"tool"`
	ToolCallID string `json:"toolCallId"`
	Status     string `json:"status"` // "running" or "completed"
}

// Callbacks receive stream progress on the calling goroutine. Either may be nil.
type Callbacks struct {
	Delta func(text string)
	Tool  func(ToolStep)
}

// Status is the final state of a turn.
type Status string

// The final states of a turn.
const (
	StatusOK        Status = "ok"
	StatusPartial   Status = "partial"
	StatusFailed    Status = "failed"
	StatusCancelled Status = "cancelled"
)

// Usage counts tokens. The API reports no cost.
type Usage struct {
	PromptTokens     int64 `json:"prompt_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
	TotalTokens      int64 `json:"total_tokens"`
}

// Result is the outcome of a turn. Content and Usage hold whatever arrived, whatever the status.
type Result struct {
	Status  Status
	Content string
	Usage   Usage
	Err     error // set when Status is failed or cancelled
}

type chunk struct {
	Choices []struct {
		Delta struct {
			Content string `json:"content"` // reasoning_content is deliberately not decoded
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *Usage `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// Chat runs one streaming turn and blocks until it ends. Cancelling ctx gives
// StatusCancelled; an expired deadline gives StatusFailed.
func (c *Client) Chat(ctx context.Context, r Request, cb Callbacks) Result {
	var res Result
	var content strings.Builder
	status, err := c.stream(ctx, r, cb, &content, &res.Usage)
	res.Status, res.Content = status, content.String()
	if err == nil {
		return res
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		res.Status, res.Err = StatusCancelled, context.Canceled
		return res
	}
	// A new error, not a wrapped one: nothing unredacted stays reachable.
	msg := err.Error()
	if key := c.key(); key != "" {
		msg = strings.ReplaceAll(msg, key, "[redacted]")
	}
	res.Status, res.Err = StatusFailed, errors.New("hermes: "+msg)
	return res
}

func (c *Client) stream(ctx context.Context, r Request, cb Callbacks, content *strings.Builder, usage *Usage) (Status, error) {
	body, err := json.Marshal(map[string]any{"model": "loker", "stream": true, "messages": r.Messages})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.key())
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if r.SessionID != "" {
		req.Header.Set("X-Hermes-Session-Id", r.SessionID)
	}
	if r.IdempotencyKey != "" {
		req.Header.Set("Idempotency-Key", r.IdempotencyKey)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return "", fmt.Errorf("HTTP %d: %s", resp.StatusCode, bytes.TrimSpace(b))
	}

	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(nil, 4<<20)
	var event, finish, failure string
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			event = ""
			continue
		}
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field { // a ":" comment line has an empty field and matches nothing
		case "event":
			event = value
		case "data":
			switch {
			case event == "hermes.tool.progress":
				var step ToolStep
				if err := json.Unmarshal([]byte(value), &step); err != nil {
					return "", fmt.Errorf("bad tool progress: %w", err)
				}
				if cb.Tool != nil {
					cb.Tool(step)
				}
			case event != "" && event != "message":
				// unknown event: ignore
			case value == "[DONE]":
				switch finish {
				case "stop":
					return StatusOK, nil
				case "length":
					return StatusPartial, nil
				case "error":
					return "", errors.New(failure)
				}
				return "", fmt.Errorf("stream ended with finish_reason %q", finish)
			default:
				var ch chunk
				if err := json.Unmarshal([]byte(value), &ch); err != nil {
					return "", fmt.Errorf("bad chunk: %w", err)
				}
				if ch.Usage != nil {
					*usage = *ch.Usage
				}
				if len(ch.Choices) == 0 {
					continue
				}
				if text := ch.Choices[0].Delta.Content; text != "" {
					content.WriteString(text)
					if cb.Delta != nil {
						cb.Delta(text)
					}
				}
				if f := ch.Choices[0].FinishReason; f != "" {
					finish = f
					if f == "error" {
						failure = "finish_reason error"
						if ch.Error != nil && ch.Error.Message != "" {
							failure = ch.Error.Message
						}
					}
				}
			}
		}
	}
	if finish == "error" {
		return "", errors.New(failure)
	}
	if err := sc.Err(); err != nil {
		return "", fmt.Errorf("stream truncated: %w", err)
	}
	return "", errors.New("stream truncated: no [DONE]")
}
