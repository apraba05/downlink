package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

// Proxy holds the drop-in OpenAI-compatible frontend.
type Proxy struct {
	Backends []Backend
	Limiter  *RateLimiter
	Cache    *PromptCache
	Log      *LatencyLog
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/chat/completions" || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	start := time.Now()

	var req chatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"invalid json"}`, http.StatusBadRequest)
		p.Log.Record("reject", "-", time.Since(start), false)
		return
	}
	if req.Stream {
		http.Error(w, `{"error":"stream not supported in this demo"}`, http.StatusBadRequest)
		p.Log.Record("reject", "-", time.Since(start), false)
		return
	}

	norm := normalizePrompt(&req)

	// 1) Cache short-circuit
	if cached, hit, err := p.Cache.Get(r.Context(), norm); err == nil && hit {
		cached.XProxyMeta = &proxyMeta{
			Path:    "cache",
			Backend: "redis",
			Latency: time.Since(start).String(),
		}
		p.Log.Record("cache", "redis", time.Since(start), true)
		writeJSON(w, http.StatusOK, cached)
		return
	}

	body, err := json.Marshal(req)
	if err != nil {
		http.Error(w, `{"error":"encode"}`, http.StatusInternalServerError)
		return
	}

	// 2) Token-bucket gate per backend → spillover / pool rate limits
	var eligible []Backend
	for _, b := range p.Backends {
		ok, err := p.Limiter.TryTake(r.Context(), b.Name)
		if err != nil {
			http.Error(w, `{"error":"rate limiter unavailable"}`, http.StatusBadGateway)
			p.Log.Record("reject", "-", time.Since(start), false)
			return
		}
		if ok {
			eligible = append(eligible, b)
		}
	}
	if len(eligible) == 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"all backends rate-limited","type":"rate_limit_error"}}`))
		p.Log.Record("reject", "-", time.Since(start), false)
		return
	}

	path := "single"
	if len(eligible) > 1 {
		path = "race"
	}

	// 3) Race (or single call); cancel losers on first success.
	// Tokens were reserved for every eligible backend; refund losers so
	// racing costs one rate-limit slot (pooling still doubles effective RPS).
	resp, backend, err := raceBackends(r.Context(), eligible, body)
	for _, b := range eligible {
		if err != nil || b.Name != backend {
			_ = p.Limiter.Refund(r.Context(), b.Name)
		}
	}
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, errRateLimited) {
			status = http.StatusTooManyRequests
		}
		http.Error(w, `{"error":"upstream failed"}`, status)
		p.Log.Record(path, backend, time.Since(start), false)
		return
	}

	_ = p.Cache.Set(r.Context(), norm, resp)

	resp.XProxyMeta = &proxyMeta{
		Path:    path,
		Backend: backend,
		Latency: time.Since(start).String(),
	}
	p.Log.Record(path, backend, time.Since(start), true)
	writeJSON(w, http.StatusOK, resp)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (p *Proxy) health(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok\n"))
}
