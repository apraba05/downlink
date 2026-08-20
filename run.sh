#!/usr/bin/env bash
# One-command demo: Redis + two mock OpenAI backends + Go speed proxy + latency bake-off.
set -euo pipefail
cd "$(dirname "$0")"
ROOT="$(pwd)"

REDIS_NAME="${REDIS_NAME:-downlink-demo-redis}"
REDIS_HOST_PORT="${REDIS_HOST_PORT:-16380}"
PROXY_PORT="${PROXY_PORT:-8080}"
MOCK_A_PORT="${MOCK_A_PORT:-8081}"
MOCK_B_PORT="${MOCK_B_PORT:-8082}"
# Per-backend Redis token bucket. Refill is kept low so the sequential pooling
# section reads cleanly on camera (capacity adds; refill does not blur the math).
RL_CAPACITY="${RL_CAPACITY:-2}"
RL_REFILL="${RL_REFILL:-0.1}"

PIDS=()

need_bin() {
  command -v "$1" >/dev/null 2>&1 || {
    echo "missing required binary: $1" >&2
    exit 1
  }
}

need_docker() {
  if docker info >/dev/null 2>&1; then
    return 0
  fi
  if sg docker -c 'docker info' >/dev/null 2>&1; then
    exec sg docker -c "\"$0\" $*"
  fi
  echo "Docker is required (and your user must reach the docker socket)." >&2
  exit 1
}

cleanup() {
  for pid in "${PIDS[@]:-}"; do
    kill "$pid" 2>/dev/null || true
  done
  wait 2>/dev/null || true
  docker rm -f "${REDIS_NAME}" >/dev/null 2>&1 || true
}
trap cleanup EXIT

need_docker "$@"
need_bin go
need_bin curl
need_bin python3

echo "==> Build"
go mod tidy
go build -o bin/speed-proxy .

echo "==> Redis"
docker rm -f "${REDIS_NAME}" >/dev/null 2>&1 || true
docker run -d --name "${REDIS_NAME}" -p "${REDIS_HOST_PORT}:6379" redis:7-alpine >/dev/null
for _ in $(seq 1 40); do
  docker exec "${REDIS_NAME}" redis-cli PING 2>/dev/null | grep -q PONG && break
  sleep 0.25
done
docker exec "${REDIS_NAME}" redis-cli PING | grep -q PONG

echo "==> Mock backends (A=200ms, B=400ms)"
./bin/speed-proxy -mode=mock -addr=":${MOCK_A_PORT}" -mock-name=a \
  -mock-latency=200ms -mock-capacity=100 -mock-refill=100 &
PIDS+=($!)
./bin/speed-proxy -mode=mock -addr=":${MOCK_B_PORT}" -mock-name=b \
  -mock-latency=400ms -mock-capacity=100 -mock-refill=100 &
PIDS+=($!)

wait_http() {
  local url=$1
  for _ in $(seq 1 40); do
    curl -sf "$url" >/dev/null 2>&1 && return 0
    sleep 0.1
  done
  echo "timeout waiting for $url" >&2
  exit 1
}
wait_http "http://127.0.0.1:${MOCK_A_PORT}/health"
wait_http "http://127.0.0.1:${MOCK_B_PORT}/health"

echo "==> Proxy (races A+B, Redis rate-limit + cache)"
./bin/speed-proxy -mode=proxy -addr=":${PROXY_PORT}" \
  -redis="127.0.0.1:${REDIS_HOST_PORT}" \
  -backends="a=http://127.0.0.1:${MOCK_A_PORT},b=http://127.0.0.1:${MOCK_B_PORT}" \
  -rl-capacity="${RL_CAPACITY}" -rl-refill="${RL_REFILL}" \
  -cache-ttl=5m &
PIDS+=($!)
wait_http "http://127.0.0.1:${PROXY_PORT}/health"

PAYLOAD='{"model":"demo","messages":[{"role":"user","content":"What is Downlink?"}]}'
PAYLOAD2='{"model":"demo","messages":[{"role":"user","content":"Explain token-bucket pooling."}]}'

curl_ms() {
  # prints: <http_code> <time_total_ms> on stdout; body discarded unless FAIL
  local url=$1
  local body=$2
  local tmp
  tmp="$(mktemp)"
  local out
  out="$(curl -sS -o "$tmp" -w "%{http_code} %{time_total}" \
    -X POST "$url" -H 'content-type: application/json' -d "$body")"
  local code time_s
  code="${out%% *}"
  time_s="${out##* }"
  local ms
  ms="$(python3 -c "print(round(float('${time_s}')*1000, 1))")"
  if [[ "$code" != "200" ]]; then
    echo "FAIL http=$code url=$url body=$(head -c 200 "$tmp")" >&2
    rm -f "$tmp"
    echo "$code $ms"
    return 1
  fi
  rm -f "$tmp"
  echo "$code $ms"
}

echo
echo "============================================================"
echo "  LATENCY BAKE-OFF  (same JSON body, raw API vs proxy)"
echo "============================================================"
printf "%-28s %10s %10s\n" "scenario" "http" "ms"
printf "%-28s %10s %10s\n" "----------------------------" "----" "------"

# Raw = hit the fast mock alone (no race, no cache).
read -r code ms < <(curl_ms "http://127.0.0.1:${MOCK_A_PORT}/v1/chat/completions" "$PAYLOAD")
printf "%-28s %10s %10s\n" "raw mock A (cold)" "$code" "$ms"

read -r code ms < <(curl_ms "http://127.0.0.1:${MOCK_B_PORT}/v1/chat/completions" "$PAYLOAD")
printf "%-28s %10s %10s\n" "raw mock B (cold)" "$code" "$ms"

# Proxy cold → race; expect ~200ms (A wins, B canceled).
read -r code ms < <(curl_ms "http://127.0.0.1:${PROXY_PORT}/v1/chat/completions" "$PAYLOAD")
printf "%-28s %10s %10s\n" "proxy race (cold)" "$code" "$ms"

# Proxy warm → Redis cache hit; expect single-digit ms.
read -r code ms < <(curl_ms "http://127.0.0.1:${PROXY_PORT}/v1/chat/completions" "$PAYLOAD")
printf "%-28s %10s %10s\n" "proxy cache (warm)" "$code" "$ms"

# Different prompt → race again (proves cache key is prompt-hash).
read -r code ms < <(curl_ms "http://127.0.0.1:${PROXY_PORT}/v1/chat/completions" "$PAYLOAD2")
printf "%-28s %10s %10s\n" "proxy race (new prompt)" "$code" "$ms"

echo
echo "==> Rate-limit pooling: 6 sequential unique prompts at proxy"
echo "    (each backend bucket = ${RL_CAPACITY} tokens @ ${RL_REFILL}/s → pooled capacity ~$((RL_CAPACITY * 2)))"
echo "    Race reserves both, refunds the loser — net cost is one token, so spillover fills B after A empties."
# Drop leftover tokens from the bake-off so the math starts at a full pool.
docker exec "${REDIS_NAME}" redis-cli KEYS 'rl:*' | xargs -r -I{} docker exec "${REDIS_NAME}" redis-cli DEL {} >/dev/null
ok=0
fail=0
for i in 1 2 3 4 5 6; do
  # Unique prompt → no cache; sequential so loser refunds land before the next take.
  if out="$(curl_ms "http://127.0.0.1:${PROXY_PORT}/v1/chat/completions" \
      "{\"model\":\"demo\",\"messages\":[{\"role\":\"user\",\"content\":\"burst-${i}-$(date +%s%N)\"}]}" 2>/dev/null)"; then
    code="${out%% *}"; ms="${out##* }"
    echo "    req $i → http=$code  ${ms}ms"
    ok=$((ok + 1))
  else
    # curl_ms still prints "code ms" on failure
    code="${out%% *}"; ms="${out##* }"
    echo "    req $i → http=$code  ${ms}ms"
    fail=$((fail + 1))
  fi
done
echo "    accepted=${ok}  rate-limited=${fail}  (raw single key would accept ≤${RL_CAPACITY})"

echo
echo "==> Done. Proxy latency table is above in the proxy process log."
echo "    Re-run a single warm hit:"
echo "      curl -s localhost:${PROXY_PORT}/v1/chat/completions -H 'content-type: application/json' -d '$PAYLOAD'"
echo
echo "Cleaning up…"
