// Package meridian is the adapter from Ask's Model port to Meridian, an
// Anthropic-Messages-compatible proxy: POST /v1/messages with SSE
// streaming. Meridian strips client tools, so none are sent; Ask asks for
// tools in plain text instead.
package meridian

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
	"time"

	"tlmsc/internal/ask"
)

// anthropicVersion is the Messages API version header Meridian expects.
const anthropicVersion = "2023-06-01"

// maxErrorBody bounds how much of an error response is read.
const maxErrorBody = 2 << 10

// Client streams completions from Meridian. It implements ask.Model.
type Client struct {
	url       string
	apiKey    string
	model     string
	maxTokens int
	debug     bool
	http      *http.Client
}

// NewClient builds a client for the Meridian at baseURL. The key is sent
// as x-api-key and never logged.
func NewClient(baseURL, apiKey, model string, maxTokens int, debug bool) *Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = 60 * time.Second
	return &Client{
		url:       strings.TrimRight(baseURL, "/") + "/v1/messages",
		apiKey:    apiKey,
		model:     model,
		maxTokens: maxTokens,
		debug:     debug,
		// No overall timeout: a stream lasts as long as the answer. The
		// caller's context bounds it.
		http: &http.Client{Transport: transport},
	}
}

type messagesRequest struct {
	Model     string        `json:"model"`
	MaxTokens int           `json:"max_tokens"`
	System    string        `json:"system,omitempty"`
	Messages  []ask.Message `json:"messages"`
	Stream    bool          `json:"stream"`
}

// Stream sends one request and calls onText with each text delta.
func (c *Client) Stream(ctx context.Context, req ask.Request, onText func(string)) (string, error) {
	body, err := json.Marshal(messagesRequest{Model: c.model, MaxTokens: c.maxTokens, System: req.System,
		Messages: req.Messages, Stream: true})
	if err != nil {
		return "", fmt.Errorf("failed to encode request: %w", err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("failed to build request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	httpReq.Header.Set("x-api-key", c.apiKey)
	httpReq.Header.Set("anthropic-version", anthropicVersion)

	resp, err := c.http.Do(httpReq)
	if err != nil {
		return "", fmt.Errorf("meridian request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("meridian: HTTP %d: %s", resp.StatusCode, errorMessage(resp.Body))
	}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		// Not streamed after all: take the whole message.
		text, err := messageText(resp.Body)
		if err == nil && text != "" {
			onText(text)
		}
		return text, err
	}
	return c.readStream(resp.Body, onText)
}

// readStream reads Anthropic stream events until message_stop.
func (c *Client) readStream(r io.Reader, onText func(string)) (string, error) {
	var text strings.Builder
	stopReason := ""
	errStop := errors.New("stop")
	err := ParseSSE(r, func(event, data string) error {
		switch event {
		case "content_block_delta":
			var ev struct {
				Delta struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"delta"`
			}
			if err := json.Unmarshal([]byte(data), &ev); err != nil {
				return fmt.Errorf("bad content_block_delta: %w", err)
			}
			if ev.Delta.Type == "text_delta" && ev.Delta.Text != "" {
				text.WriteString(ev.Delta.Text)
				onText(ev.Delta.Text)
			}
		case "message_delta":
			var ev struct {
				Delta struct {
					StopReason string `json:"stop_reason"`
				} `json:"delta"`
			}
			if json.Unmarshal([]byte(data), &ev) == nil && ev.Delta.StopReason != "" {
				stopReason = ev.Delta.StopReason
			}
		case "error":
			var ev struct {
				Error struct {
					Type    string `json:"type"`
					Message string `json:"message"`
				} `json:"error"`
			}
			_ = json.Unmarshal([]byte(data), &ev)
			return fmt.Errorf("meridian stream error: %s: %s", ev.Error.Type, ev.Error.Message)
		case "message_stop":
			return errStop
		}
		return nil
	})
	if errors.Is(err, errStop) {
		if c.debug && stopReason != "" && stopReason != "end_turn" {
			fmt.Printf("[ask] Model stopped with %s\n", stopReason)
		}
		return text.String(), nil
	}
	if err != nil {
		return text.String(), err
	}
	return text.String(), fmt.Errorf("meridian stream ended before message_stop")
}

// ParseSSE reads a text/event-stream and calls fn with each event's name
// and data (data lines joined with newlines). An event without a name is
// "message". It stops at the first error fn returns.
func ParseSSE(r io.Reader, fn func(event, data string) error) error {
	br := bufio.NewReader(r)
	event := ""
	var data []string
	dispatch := func() error {
		defer func() { event, data = "", nil }()
		if data == nil {
			return nil
		}
		name := event
		if name == "" {
			name = "message"
		}
		return fn(name, strings.Join(data, "\n"))
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil && err != io.EOF {
			return fmt.Errorf("failed to read stream: %w", err)
		}
		eof := err == io.EOF
		line = strings.TrimRight(line, "\r\n")
		switch {
		case line == "":
			if !eof {
				if derr := dispatch(); derr != nil {
					return derr
				}
			}
		case strings.HasPrefix(line, ":"):
			// Comment.
		default:
			field, value, _ := strings.Cut(line, ":")
			value = strings.TrimPrefix(value, " ")
			switch field {
			case "event":
				event = value
			case "data":
				data = append(data, value)
			}
		}
		if eof {
			return dispatch()
		}
	}
}

// errorMessage pulls the message out of an Anthropic-style error body.
func errorMessage(r io.Reader) string {
	b, _ := io.ReadAll(io.LimitReader(r, maxErrorBody))
	var e struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(b, &e) == nil && e.Error.Message != "" {
		return e.Error.Message
	}
	return strings.TrimSpace(string(b))
}

// messageText joins the text blocks of a non-streamed message.
func messageText(r io.Reader) (string, error) {
	var m struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.NewDecoder(r).Decode(&m); err != nil {
		return "", fmt.Errorf("failed to decode message: %w", err)
	}
	var sb strings.Builder
	for _, c := range m.Content {
		if c.Type == "text" {
			sb.WriteString(c.Text)
		}
	}
	return sb.String(), nil
}
