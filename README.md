# Go OpenAI-Compatible Speed Proxy

Go networking/concurrency, Redis-backed rate limiting and caching, LLM API integration, systems thinking about latency/throughput tradeoffs.

**Live demo:** https://downlink.ashanpraba.com

The demo runs entirely in the browser against seeded data — no API keys,
no accounts, and no external services required.

## Stack

- Go
- Redis
- AWS Bedrock or OpenAI API
- Docker

## How it works

- Write a Go HTTP server exposing POST /v1/chat/completions matching OpenAI's schema.
- Configure two backend keys/providers (e.g. OpenAI + Bedrock-hosted model or two OpenAI keys) and fire both concurrently, returning the first successful response and canceling the loser via context.
- A Redis token-bucket rate limiter per backend key so requests spill over to whichever key has capacity, effectively pooling rate limits.
- A simple Redis cache keyed on a hash of the normalized prompt (or embedding similarity via a cheap cosine check) to short-circuit repeated queries.
- Instrument and log latency per request (cache hit vs race vs single-backend) to a console table.
- Record a 90s clip: same curl request run against raw API vs proxy, showing latency numbers side by side.

## Running locally

```bash
cd src
bash run.sh
```

Then open the printed URL. A prebuilt static version of the UI lives in
`src/web/` and can be opened directly with no server.
