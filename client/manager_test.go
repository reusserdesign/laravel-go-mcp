package client_test

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/reusserdesign/laravel-go-mcp/client"
	"github.com/reusserdesign/laravel-go-mcp/client/clienttest"
)

func TestTheManagerBuildsAndKeepsRegisteredClients(t *testing.T) {
	manager := client.NewManager(nil)
	builds := 0
	manager.Register("weather", func() (*client.Client, error) {
		builds++
		return clienttest.NewFake(t).Tool("current-weather", "Sunny.").Client(), nil
	})

	first, err := manager.Client("weather")
	if err != nil {
		t.Fatal(err)
	}
	second, _ := manager.Client("weather")
	if first != second || builds != 1 || first.Name() != "weather" {
		t.Fatalf("expected one memoized client named weather, got %d builds", builds)
	}

	built, _ := manager.Build("weather")
	if built == first || builds != 2 {
		t.Fatal("expected Build to build a fresh client")
	}

	if _, err := manager.Client("missing"); err == nil || err.Error() != "MCP client [missing] has not been registered." {
		t.Fatalf("expected an unregistered error, got %v", err)
	}
}

func TestReregisteringAClientClosesAndReplacesIt(t *testing.T) {
	manager := client.NewManager(nil)
	old := clienttest.NewFake(t).Client()
	manager.Fake("weather", old)
	if err := old.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got, _ := manager.Client("weather"); got != old {
		t.Fatal("expected the fake")
	}

	replacement := clienttest.NewFake(t).Client()
	manager.Fake("weather", replacement)
	if old.Connected() {
		t.Fatal("expected the old client closed")
	}
	if got, _ := manager.Client("weather"); got != replacement {
		t.Fatal("expected the replacement")
	}
}

func TestDisconnectAllClosesAndForgetsClients(t *testing.T) {
	manager := client.NewManager(nil)
	builds := 0
	manager.Register("weather", func() (*client.Client, error) {
		builds++
		return clienttest.NewFake(t).Client(), nil
	})

	c, _ := manager.Client("weather")
	_ = c.Connect(context.Background())
	if err := manager.DisconnectAll(); err != nil {
		t.Fatal(err)
	}
	if c.Connected() {
		t.Fatal("expected the client closed")
	}
	again, _ := manager.Client("weather")
	if again == c || builds != 2 {
		t.Fatal("expected the client built again")
	}
}

func TestAFactoryErrorPropagates(t *testing.T) {
	manager := client.NewManager(nil)
	manager.Register("broken", func() (*client.Client, error) { return nil, errors.New("no credentials") })
	manager.Register("empty", func() (*client.Client, error) { return nil, nil })

	if _, err := manager.Client("broken"); err == nil || err.Error() != "no credentials" {
		t.Fatalf("expected the factory's error, got %v", err)
	}
	if _, err := manager.Client("empty"); err == nil {
		t.Fatal("expected an error for a nil client")
	}
}

func TestTheManagerBuildsWebClientsFromConfig(t *testing.T) {
	server, headers := recordingServer(t)
	manager := client.NewManager(map[string]client.Config{
		"github": {
			URL:             server.URL,
			Token:           "ghp_secret",
			Headers:         map[string]string{"X-MCP-Readonly": "true", "X-Empty": ""},
			Timeout:         5 * time.Second,
			ProtocolVersion: latest,
			Tools:           client.ToolFilter{Except: []string{"cached"}},
		},
	})

	c, err := manager.Client("github")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Transport().(*client.HTTPTransport); !ok {
		t.Fatalf("expected an HTTP transport, got %T", c.Transport())
	}
	if _, err := c.Tools(context.Background()); err != nil {
		t.Fatal(err)
	}
	sent := headers()[0]
	if sent.Get("Authorization") != "Bearer ghp_secret" || sent.Get("X-Mcp-Readonly") != "true" {
		t.Fatalf("expected the token and headers, got %v", sent)
	}
	if _, present := sent["X-Empty"]; present {
		t.Fatal("expected empty headers skipped")
	}
	if c.AllowsTool("cached") {
		t.Fatal("expected the tool filter applied")
	}
}

func TestTheManagerBuildsLocalClientsFromConfig(t *testing.T) {
	executable, _ := os.Executable()
	manager := client.NewManager(map[string]client.Config{
		"weather": {
			Command: executable,
			Args:    []string{"-test.run=^$"},
			Env:     map[string]string{stdioMode: "serve", "WEATHER_STATION": "KPDX", "UNSET": ""},
			Tools:   client.ToolFilter{Only: []string{"env"}},
		},
	})
	t.Cleanup(func() { _ = manager.DisconnectAll() })

	c, err := manager.Client("weather")
	if err != nil {
		t.Fatal(err)
	}
	tools, err := c.Tools(context.Background())
	if err != nil || !slices.Equal(names(tools), []string{"env"}) {
		t.Fatalf("expected only the env tool, got %v, %v", names(tools), err)
	}
	station, err := tools[0].Call(context.Background(), map[string]any{"name": "WEATHER_STATION"})
	if err != nil || station.Text() != "KPDX" {
		t.Fatalf("expected the configured environment, got %v, %v", station, err)
	}
}

func TestAConfigNeedsAURLOrACommand(t *testing.T) {
	manager := client.NewManager(map[string]client.Config{"nothing": {Token: "x"}})

	if _, err := manager.Client("nothing"); err == nil || err.Error() != "MCP client [nothing] must define a [URL] or [Command]." {
		t.Fatalf("expected a config error, got %v", err)
	}
}

func TestARegisteredClientWinsOverItsConfig(t *testing.T) {
	manager := client.NewManager(map[string]client.Config{"weather": {URL: "https://unused.example.com"}})
	fake := clienttest.NewFake(t).Tool("faked", "yes")
	manager.Fake("weather", fake.Client())

	c, _ := manager.Client("weather")
	tools, err := c.Tools(context.Background())
	if err != nil || !slices.Equal(names(tools), []string{"faked"}) {
		t.Fatalf("expected the fake, got %v, %v", names(tools), err)
	}
	if !slices.Equal(manager.Names(), []string{"weather"}) {
		t.Fatalf("unexpected names %v", manager.Names())
	}
}

func TestConfigAppliesCacheAndPinnedVersion(t *testing.T) {
	s, server := newCacheServer(t)
	manager := client.NewManager(map[string]client.Config{
		"cached": {URL: server.URL, Cache: client.NewMemoryCache(), ProtocolVersion: latest},
	})

	c, _ := manager.Client("cached")
	for range 2 {
		if _, err := c.Tools(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if s.requests("tools/list") != 1 {
		t.Fatalf("expected the cache configured, got %d requests", s.requests("tools/list"))
	}

	pinned := client.NewManager(map[string]client.Config{"bad": {URL: server.URL, ProtocolVersion: "1999-01-01"}})
	bad, _ := pinned.Client("bad")
	if err := bad.Connect(context.Background()); err == nil || !contains(err.Error(), "does not support protocol version [1999-01-01]") {
		t.Fatalf("expected an unsupported version, got %v", err)
	}
}

func TestManagerOptionsApplyToEveryConfiguredClient(t *testing.T) {
	server, headers := recordingServer(t)
	manager := client.NewManager(map[string]client.Config{"a": {URL: server.URL}}, client.WithClientInfo("Fleet", "9.9.9"))

	c, _ := manager.Client("a")
	if err := c.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(headers()) != 1 {
		t.Fatal("expected one request")
	}
	if info := c.DiscoverResult(); info == nil {
		t.Fatal("expected a discover result")
	}
}
