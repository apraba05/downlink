package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// OpenAI-compatible chat completion request/response (subset we need).

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatRequest struct {
	Model    string        `json:"model"`
	Messages []chatMessage `json:"messages"`
	Stream   bool          `json:"stream,omitempty"`
}

type chatChoice struct {
	Index        int         `json:"index"`
	Message      chatMessage `json:"message"`
	FinishReason string      `json:"finish_reason"`
}

type chatUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

type chatResponse struct {
	ID      string       `json:"id"`
	Object  string       `json:"object"`
	Created int64        `json:"created"`
	Model   string       `json:"model"`
	Choices []chatChoice `json:"choices"`
	Usage   chatUsage    `json:"usage"`
	// Proxy-only annotation so the demo can show which path won.
	XProxyMeta *proxyMeta `json:"x_proxy_meta,omitempty"`
}

type proxyMeta struct {
	Path    string `json:"path"`    // cache | race | single
	Backend string `json:"backend"` // which upstream answered
	Latency string `json:"latency"`
}

type Backend struct {
	Name   string // e.g. "a" / "b" — used as rate-limit + log key
	BaseURL string
	APIKey  string
}

func normalizePrompt(req *chatRequest) string {
	var b strings.Builder
	for _, m := range req.Messages {
		b.WriteString(strings.ToLower(strings.TrimSpace(m.Role)))
		b.WriteByte(':')
		b.WriteString(strings.ToLower(strings.TrimSpace(m.Content)))
		b.WriteByte('\n')
	}
	return b.String()
}

func callBackend(ctx context.Context, b Backend, body []byte) (*chatResponse, error) {
	url := strings.TrimRight(b.BaseURL, "/") + "/v1/chat/completions"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if b.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+b.APIKey)
	}

	resp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, errRateLimited
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%s: HTTP %d: %s", b.Name, resp.StatusCode, truncate(string(raw), 200))
	}

	var out chatResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("%s: decode: %w", b.Name, err)
	}
	return &out, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// Fixed clock helper so mock responses look realistic.
func nowUnix() int64 { return time.Now().Unix() }
