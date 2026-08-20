package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"
)

func main() {
	mode := flag.String("mode", "proxy", "proxy | mock")
	addr := flag.String("addr", ":8080", "listen address")
	redisAddr := flag.String("redis", "127.0.0.1:6379", "redis host:port")
	backendsFlag := flag.String("backends", "", "comma-separated name=url pairs (proxy mode)")
	cacheTTL := flag.Duration("cache-ttl", 5*time.Minute, "prompt cache TTL")
	rlCapacity := flag.Int("rl-capacity", 2, "token-bucket capacity per backend")
	rlRefill := flag.Float64("rl-refill", 2.0, "token-bucket refill rate (tokens/sec) per backend")

	// mock-mode knobs
	mockName := flag.String("mock-name", "a", "mock backend name")
	mockLatency := flag.Duration("mock-latency", 200*time.Millisecond, "artificial latency")
	mockCap := flag.Int("mock-capacity", 100, "mock in-process bucket capacity")
	mockRefill := flag.Float64("mock-refill", 100, "mock in-process refill/sec")
	flag.Parse()

	switch *mode {
	case "mock":
		runMock(*addr, *mockName, *mockLatency, *mockCap, *mockRefill)
	case "proxy":
		runProxy(*addr, *redisAddr, *backendsFlag, *cacheTTL, *rlCapacity, *rlRefill)
	default:
		fmt.Fprintf(os.Stderr, "unknown mode %q\n", *mode)
		os.Exit(2)
	}
}

func runMock(addr, name string, latency time.Duration, cap int, refill float64) {
	m := &MockServer{
		Name:     name,
		Latency:  latency,
		Capacity: cap,
		RefillHz: refill,
	}
	srv := &http.Server{Addr: addr, Handler: m}
	log.Printf("mock backend %q listening on %s (latency=%s)", name, addr, latency)
	serveUntilSignal(srv)
}

func runProxy(addr, redisAddr, backendsFlag string, cacheTTL time.Duration, rlCap int, rlRefill float64) {
	backends := parseBackends(backendsFlag)
	if len(backends) == 0 {
		log.Fatal("proxy mode requires -backends name=url[,name=url…]")
	}

	rdb := redis.NewClient(&redis.Options{Addr: redisAddr})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := rdb.Ping(ctx).Err(); err != nil {
		log.Fatalf("redis ping %s: %v", redisAddr, err)
	}

	p := &Proxy{
		Backends: backends,
		Limiter:  NewRateLimiter(rdb, rlCap, rlRefill),
		Cache:    NewPromptCache(rdb, cacheTTL),
		Log:      NewLatencyLog(),
	}

	mux := http.NewServeMux()
	mux.Handle("/v1/chat/completions", p)
	mux.HandleFunc("/health", p.health)

	srv := &http.Server{Addr: addr, Handler: mux}
	names := make([]string, len(backends))
	for i, b := range backends {
		names[i] = b.Name + "=" + b.BaseURL
	}
	log.Printf("proxy listening on %s  backends=[%s]  rl=%d@%.1f/s  cache-ttl=%s",
		addr, strings.Join(names, " "), rlCap, rlRefill, cacheTTL)
	serveUntilSignal(srv)
	p.Log.Summary()
}

func parseBackends(s string) []Backend {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	var out []Backend
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		name, url, ok := strings.Cut(part, "=")
		if !ok || name == "" || url == "" {
			log.Fatalf("bad -backends entry %q (want name=url)", part)
		}
		out = append(out, Backend{
			Name:    name,
			BaseURL: url,
			APIKey:  os.Getenv("BACKEND_KEY_" + strings.ToUpper(name)),
		})
	}
	return out
}

func serveUntilSignal(srv *http.Server) {
	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("listen: %v", err)
		}
	}()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	<-sig
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}
