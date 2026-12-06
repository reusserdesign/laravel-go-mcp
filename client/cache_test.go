package client_test

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/reusserdesign/laravel-go-mcp/client"
)

// cacheServer is a modern server whose results carry cache hints, counting
// the requests for each method.
type cacheServer struct {
	mu    sync.Mutex
	count map[string]int
	ttlMs float64
}

func newCacheServer(t *testing.T) (*cacheServer, *httptest.Server) {
	s := &cacheServer{count: map[string]int{}, ttlMs: 60_000}
	server := httptest.NewServer(s)
	t.Cleanup(server.Close)

	return s, server
}

func (s *cacheServer) requests(method string) int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.count[method]
}

func (s *cacheServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	_ = json.UnmarshalRead(r.Body, &body)
	method, _ := body["method"].(string)
	params, _ := body["params"].(map[string]any)

	s.mu.Lock()
	s.count[method]++
	ttl := s.ttlMs
	s.mu.Unlock()

	var result map[string]any
	switch method {
	case "server/discover":
		result = modernDiscover(latest)
	case "tools/list":
		result = map[string]any{"tools": []any{map[string]any{"name": "cached", "description": r.Header.Get("Authorization")}}, "ttlMs": ttl, "cacheScope": "public"}
	case "prompts/list":
		result = map[string]any{"prompts": []any{}, "ttlMs": 0, "cacheScope": "public"}
	case "resources/list":
		if _, ok := params["cursor"]; ok {
			result = map[string]any{"resources": []any{map[string]any{"uri": "x://2", "name": "2"}}, "ttlMs": ttl}
		} else {
			result = map[string]any{"resources": []any{map[string]any{"uri": "x://1", "name": "1"}}, "nextCursor": "page-2", "ttlMs": ttl}
		}
	case "resources/read":
		uri, _ := params["uri"].(string)
		result = map[string]any{"contents": []any{map[string]any{"uri": uri, "text": uri + " for " + r.Header.Get("Authorization")}}, "ttlMs": ttl, "cacheScope": "private"}
		if uri == "x://interim" {
			result["resultType"] = "incomplete"
		}
	}
	if _, ok := result["resultType"]; !ok {
		result["resultType"] = "complete"
	}

	w.Header().Set("Content-Type", "application/json")
	encoded, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": body["id"], "result": result})
	_, _ = w.Write(encoded)
}

func TestAFreshResultIsServedFromTheCache(t *testing.T) {
	s, server := newCacheServer(t)
	c := client.Web(server.URL, client.WithCache(client.NewMemoryCache()))
	ctx := context.Background()

	for range 3 {
		if _, err := c.Tools(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := s.requests("tools/list"); got != 1 {
		t.Fatalf("expected one tools/list, got %d", got)
	}
}

func TestItRefetchesOnceTheTTLElapses(t *testing.T) {
	s, server := newCacheServer(t)
	cache := client.NewMemoryCache()
	now := time.Now()
	cache.SetClock(func() time.Time { return now })
	c := client.Web(server.URL, client.WithCache(cache))
	ctx := context.Background()

	_, _ = c.Tools(ctx)
	now = now.Add(59 * time.Second)
	_, _ = c.Tools(ctx)
	if got := s.requests("tools/list"); got != 1 {
		t.Fatalf("expected the cached result within the ttl, got %d requests", got)
	}
	now = now.Add(2 * time.Second)
	_, _ = c.Tools(ctx)
	if got := s.requests("tools/list"); got != 2 {
		t.Fatalf("expected a refetch after the ttl, got %d requests", got)
	}
}

func TestTheTTLIsCappedAtADay(t *testing.T) {
	s, server := newCacheServer(t)
	s.ttlMs = float64((72 * time.Hour).Milliseconds())
	cache := client.NewMemoryCache()
	now := time.Now()
	cache.SetClock(func() time.Time { return now })
	c := client.Web(server.URL, client.WithCache(cache))
	ctx := context.Background()

	_, _ = c.Tools(ctx)
	now = now.Add(25 * time.Hour)
	_, _ = c.Tools(ctx)
	if got := s.requests("tools/list"); got != 2 {
		t.Fatalf("expected the ttl capped at a day, got %d requests", got)
	}
}

func TestAResultMarkedStaleIsNeverCached(t *testing.T) {
	s, server := newCacheServer(t)
	cache := client.NewMemoryCache()
	c := client.Web(server.URL, client.WithCache(cache))

	_, _ = c.Prompts(context.Background())
	_, _ = c.Prompts(context.Background())
	if got := s.requests("prompts/list"); got != 2 {
		t.Fatalf("expected no caching, got %d requests", got)
	}
}

func TestPrivateResultsStayInTheirAuthorizationContext(t *testing.T) {
	s, server := newCacheServer(t)
	cache := client.NewMemoryCache()
	alice := client.Web(server.URL, client.WithCache(cache), client.WithToken("alice"))
	bob := client.Web(server.URL, client.WithCache(cache), client.WithToken("bob"))
	ctx := context.Background()

	first, err := alice.ReadResource(ctx, "x://doc")
	if err != nil {
		t.Fatal(err)
	}
	second, err := bob.ReadResource(ctx, "x://doc")
	if err != nil {
		t.Fatal(err)
	}
	if first.Content() != "x://doc for Bearer alice" || second.Content() != "x://doc for Bearer bob" {
		t.Fatalf("private results leaked: %q, %q", first.Content(), second.Content())
	}
	if got := s.requests("resources/read"); got != 2 {
		t.Fatalf("expected a read per context, got %d", got)
	}

	again, _ := alice.ReadResource(ctx, "x://doc")
	if again.Content() != first.Content() || s.requests("resources/read") != 2 {
		t.Fatal("expected alice's read cached")
	}
}

func TestPublicResultsAreSharedAcrossContexts(t *testing.T) {
	s, server := newCacheServer(t)
	cache := client.NewMemoryCache()
	ctx := context.Background()

	_, _ = client.Web(server.URL, client.WithCache(cache), client.WithToken("alice")).Tools(ctx)
	tools, _ := client.Web(server.URL, client.WithCache(cache), client.WithToken("bob")).Tools(ctx)

	if got := s.requests("tools/list"); got != 1 {
		t.Fatalf("expected the public listing shared, got %d requests", got)
	}
	if tools[0].Description != "Bearer alice" {
		t.Fatalf("expected alice's cached listing, got %q", tools[0].Description)
	}
}

func TestAPartitionSeparatesPrivateResultsOfOneToken(t *testing.T) {
	s, server := newCacheServer(t)
	cache := client.NewMemoryCache()
	ctx := context.Background()

	_, _ = client.Web(server.URL, client.WithCache(cache), client.WithCachePartition("user-1")).ReadResource(ctx, "x://doc")
	_, _ = client.Web(server.URL, client.WithCache(cache), client.WithCachePartition("user-2")).ReadResource(ctx, "x://doc")

	if got := s.requests("resources/read"); got != 2 {
		t.Fatalf("expected a read per partition, got %d", got)
	}
}

func TestOneResourceIsNeverServedForAnother(t *testing.T) {
	_, server := newCacheServer(t)
	c := client.Web(server.URL, client.WithCache(client.NewMemoryCache()))
	ctx := context.Background()

	a, _ := c.ReadResource(ctx, "x://a")
	b, _ := c.ReadResource(ctx, "x://b")
	if a.Content() == b.Content() {
		t.Fatalf("expected different contents, got %q twice", a.Content())
	}
}

func TestInterimAndPaginatedResultsAreNeverCached(t *testing.T) {
	s, server := newCacheServer(t)
	c := client.Web(server.URL, client.WithCache(client.NewMemoryCache()))
	ctx := context.Background()

	_, _ = c.ReadResource(ctx, "x://interim")
	_, _ = c.ReadResource(ctx, "x://interim")
	if got := s.requests("resources/read"); got != 2 {
		t.Fatalf("expected the interim result uncached, got %d", got)
	}

	for range 2 {
		resources, err := c.Resources(ctx)
		if err != nil || len(resources) != 2 {
			t.Fatalf("expected both pages, got %v, %v", resources, err)
		}
	}
	if got := s.requests("resources/list"); got != 4 {
		t.Fatalf("expected neither the first page nor a cursor's cached, got %d", got)
	}
}

func TestTheCacheIsOffUntilAsked(t *testing.T) {
	s, server := newCacheServer(t)
	c := client.Web(server.URL)

	_, _ = c.Tools(context.Background())
	_, _ = c.Tools(context.Background())
	if got := s.requests("tools/list"); got != 2 {
		t.Fatalf("expected no caching, got %d", got)
	}
}

func TestACacheHitNeedsNoConnection(t *testing.T) {
	s, server := newCacheServer(t)
	cache := client.NewMemoryCache()
	ctx := context.Background()

	_, _ = client.Web(server.URL, client.WithCache(cache)).Tools(ctx)
	fresh := client.Web(server.URL, client.WithCache(cache))
	if _, err := fresh.Tools(ctx); err != nil {
		t.Fatal(err)
	}
	if fresh.Connected() || s.requests("server/discover") != 1 {
		t.Fatal("expected the cached listing without connecting")
	}
}

func TestTheLaravelCacheStoresResponsesInTheApplicationsStore(t *testing.T) {
	s, server := newCacheServer(t)
	ctx := app(t).Context()
	c := client.Web(server.URL, client.WithCache(client.LaravelCache("")))

	for range 2 {
		if _, err := c.Tools(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := s.requests("tools/list"); got != 1 {
		t.Fatalf("expected the application's cache used, got %d requests", got)
	}

	store := client.LaravelCache("")
	if err := store.Put(ctx, "mcp:test", []byte(`{"a":1}`), time.Minute); err != nil {
		t.Fatal(err)
	}
	value, ok, err := store.Get(ctx, "mcp:test")
	if err != nil || !ok || string(value) != `{"a":1}` {
		t.Fatalf("unexpected %s, %v, %v", value, ok, err)
	}
	if _, ok, _ := store.Get(ctx, "mcp:missing"); ok {
		t.Fatal("expected a miss")
	}
}

func TestTheMemoryCacheExpiresEntries(t *testing.T) {
	cache := client.NewMemoryCache()
	now := time.Now()
	cache.SetClock(func() time.Time { return now })
	ctx := context.Background()

	_ = cache.Put(ctx, "key", []byte("value"), time.Second)
	if value, ok, _ := cache.Get(ctx, "key"); !ok || string(value) != "value" || cache.Len() != 1 {
		t.Fatal("expected a hit")
	}
	now = now.Add(time.Second)
	if _, ok, _ := cache.Get(ctx, "key"); ok || cache.Len() != 0 {
		t.Fatal("expected the entry expired")
	}
}
