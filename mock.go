package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// Mock OpenAI-compatible upstream with configurable latency and a simple
// in-process token bucket (so the proxy's Redis limiter is the interesting one,
// but raw curls against a mock can still show "slow + limited" behavior).

type MockServer struct {
	Name     string
	Latency  time.Duration
	Capacity int
	RefillHz float64

	mu     sync.Mutex
	tokens float64
	ts     time.Time
	seq    atomic.Uint64
}

func (m *MockServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/health" {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
		return
	}
	if r.URL.Path != "/v1/chat/completions" || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}

	if !m.take() {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"mock rate limited","type":"rate_limit_error"}}`))
		return
	}

	var req chatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"bad json"}`, http.StatusBadRequest)
		return
	}

	timer := time.NewTimer(m.Latency)
	defer timer.Stop()
	select {
	case <-r.Context().Done():
		// Canceled by the proxy race — this is the "loser" path.
		return
	case <-timer.C:
	}

	prompt := ""
	if len(req.Messages) > 0 {
		prompt = req.Messages[len(req.Messages)-1].Content
	}
	id := fmt.Sprintf("chatcmpl-mock-%s-%d", m.Name, m.seq.Add(1))
	model := req.Model
	if model == "" {
		model = "mock-" + m.Name
	}
	resp := chatResponse{
		ID:      id,
		Object:  "chat.completion",
		Created: nowUnix(),
		Model:   model,
		Choices: []chatChoice{{
			Index: 0,
			Message: chatMessage{
				Role:    "assistant",
				Content: fmt.Sprintf("[backend %s] echo: %s", m.Name, prompt),
			},
			FinishReason: "stop",
		}},
		Usage: chatUsage{PromptTokens: 8, CompletionTokens: 12, TotalTokens: 20},
	}
	writeJSON(w, http.StatusOK, resp)
}

func (m *MockServer) take() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	if m.ts.IsZero() {
		m.tokens = float64(m.Capacity)
		m.ts = now
	}
	elapsed := now.Sub(m.ts).Seconds()
	m.tokens = min(float64(m.Capacity), m.tokens+elapsed*m.RefillHz)
	m.ts = now
	if m.tokens < 1 {
		return false
	}
	m.tokens--
	return true
}
