package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

// Prompt cache: SHA-256 of the normalized prompt → cached chatResponse JSON.

type PromptCache struct {
	rdb *redis.Client
	ttl time.Duration
}

func NewPromptCache(rdb *redis.Client, ttl time.Duration) *PromptCache {
	return &PromptCache{rdb: rdb, ttl: ttl}
}

func cacheKey(normalized string) string {
	sum := sha256.Sum256([]byte(normalized))
	return "cache:" + hex.EncodeToString(sum[:])
}

func (c *PromptCache) Get(ctx context.Context, normalized string) (*chatResponse, bool, error) {
	raw, err := c.rdb.Get(ctx, cacheKey(normalized)).Bytes()
	if err == redis.Nil {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("cache get: %w", err)
	}
	var resp chatResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, false, err
	}
	return &resp, true, nil
}

func (c *PromptCache) Set(ctx context.Context, normalized string, resp *chatResponse) error {
	// Do not persist proxy meta in the cache — stamp it fresh on hit.
	cp := *resp
	cp.XProxyMeta = nil
	raw, err := json.Marshal(cp)
	if err != nil {
		return err
	}
	return c.rdb.Set(ctx, cacheKey(normalized), raw, c.ttl).Err()
}
