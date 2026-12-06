package client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"fmt"
	"slices"
	"sync"
	"time"

	"go.laravel.com/cache"

	mcp "github.com/reusserdesign/laravel-go-mcp"
)

// MaxCacheTTL caps how long a response is cached, whatever ttlMs the server
// sends.
const MaxCacheTTL = 24 * time.Hour

// cacheableMethods are the methods whose results servers give cache hints.
var cacheableMethods = mcp.CacheableMethods()

// Cache stores responses that servers mark cacheable, by ttlMs and
// cacheScope. [NewMemoryCache] keeps them in this process, and [LaravelCache]
// in one of the application's cache stores.
type Cache interface {
	// Get returns the value stored at key, reporting false when there's none
	// or it expired.
	Get(ctx context.Context, key string) ([]byte, bool, error)
	// Put stores value at key for ttl.
	Put(ctx context.Context, key string, value []byte, ttl time.Duration) error
}

// MemoryCache is a [Cache] in this process's memory. It's safe for
// concurrent use.
type MemoryCache struct {
	mu      sync.Mutex
	now     func() time.Time
	entries map[string]memoryEntry
}

type memoryEntry struct {
	value   []byte
	expires time.Time
}

// NewMemoryCache returns an empty in-memory cache.
func NewMemoryCache() *MemoryCache {
	return &MemoryCache{now: time.Now, entries: map[string]memoryEntry{}}
}

// SetClock makes the cache tell time with now, such as a test's fake clock.
func (c *MemoryCache) SetClock(now func() time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = now
}

// Get returns the value at key, unless it expired.
func (c *MemoryCache) Get(_ context.Context, key string) ([]byte, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	entry, ok := c.entries[key]
	if !ok {
		return nil, false, nil
	}
	if !c.now().Before(entry.expires) {
		delete(c.entries, key)
		return nil, false, nil
	}

	return slices.Clone(entry.value), true, nil
}

// Put stores value at key for ttl.
func (c *MemoryCache) Put(_ context.Context, key string, value []byte, ttl time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.entries[key] = memoryEntry{value: slices.Clone(value), expires: c.now().Add(ttl)}

	return nil
}

// Len is how many entries the cache holds, including expired ones not yet
// read.
func (c *MemoryCache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return len(c.entries)
}

// LaravelCache is a [Cache] in the store of the application in each request's
// context named store, such as "redis", or the default store, set by
// CACHE_STORE, when store is empty. The context of every client call must
// then carry the application, as a request's or a command's does.
func LaravelCache(store string) Cache {
	return laravelCache{store: store}
}

type laravelCache struct{ store string }

func (c laravelCache) resolve(ctx context.Context) *cache.Cache {
	if c.store == "" {
		return cache.From(ctx)
	}

	return cache.Use(c.store)
}

// Get reads the value at key from the application's store.
func (c laravelCache) Get(ctx context.Context, key string) ([]byte, bool, error) {
	value, ok, err := c.resolve(ctx).Get[string](ctx, key)
	if err != nil || !ok {
		return nil, false, err
	}

	return []byte(value), true, nil
}

// Put writes the value at key to the application's store.
func (c laravelCache) Put(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	return c.resolve(ctx).Put(ctx, key, string(value), ttl)
}

// responseCache caches the results of cacheable requests, keyed by the
// server, the authorization context unless the server marks a result
// public, the method, and its params.
type responseCache struct {
	store Cache
	// partition separates authorization contexts that share credentials,
	// such as one per user.
	partition string
}

// remember is the cached result of req, or fetch's, which it caches as the
// server's hints allow.
func (c *responseCache) remember(ctx context.Context, req request, transport Transport, fetch func() (map[string]any, error)) (map[string]any, error) {
	if !cacheableRequest(req) {
		return fetch()
	}

	shared, private, err := c.keys(ctx, req, transport)
	if err != nil {
		return nil, err
	}

	for _, key := range []string{private, shared} {
		raw, ok, err := c.store.Get(ctx, key)
		if err != nil || !ok {
			continue
		}
		var cached map[string]any
		if json.Unmarshal(raw, &cached) == nil {
			return cached, nil
		}
	}

	result, err := fetch()
	if err != nil {
		return nil, err
	}

	if resultType, ok := result["resultType"].(string); ok && resultType != "complete" {
		return result, nil
	}
	if cursor, ok := result["nextCursor"].(string); ok && cursor != "" {
		return result, nil
	}
	ttlMs, _ := result["ttlMs"].(float64)
	ttl := min(time.Duration(ttlMs)*time.Millisecond, MaxCacheTTL)
	if ttl <= 0 {
		return result, nil
	}

	key := private
	if result["cacheScope"] == "public" {
		key = shared
	}
	if encoded, err := json.Marshal(result, json.Deterministic(true)); err == nil {
		_ = c.store.Put(ctx, key, encoded, ttl)
	}

	return result, nil
}

func cacheableRequest(req request) bool {
	if !slices.Contains(cacheableMethods, req.method) {
		return false
	}
	for _, key := range []string{"cursor", "inputResponses", "requestState"} {
		if value, ok := req.params[key]; ok && value != nil {
			return false
		}
	}

	return true
}

// keys are the shared and private keys of req's result.
func (c *responseCache) keys(ctx context.Context, req request, transport Transport) (string, string, error) {
	identity := Identity{Server: map[string]any{"driver": fmt.Sprintf("%T", transport)}}
	if identified, ok := transport.(Identified); ok {
		var err error
		if identity, err = identified.Identity(ctx); err != nil {
			return "", "", err
		}
	}

	server := digest(identity.Server)
	private := digest([]any{c.partition, identity.Server, identity.Credentials})
	params := digest(req.params)

	return "mcp:" + server + ":public:" + req.method + ":" + params,
		"mcp:" + server + ":" + private + ":" + req.method + ":" + params,
		nil
}

// digest is a SHA-256 of value's JSON, with object keys sorted.
func digest(value any) string {
	encoded, err := json.Marshal(value, json.Deterministic(true))
	if err != nil {
		encoded = fmt.Appendf(nil, "%v", value)
	}
	sum := sha256.Sum256(encoded)

	return hex.EncodeToString(sum[:])
}
