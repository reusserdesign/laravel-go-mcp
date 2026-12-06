package mcp

import (
	"context"
	"encoding/json/v2"
	"os"
	"slices"
	"strings"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/console"
	"go.laravel.com/laraveltest"
)

// inspected runs mcp:inspector with arguments against servers, returning
// the Inspector's arguments, environment, and configuration.
func inspected(t *testing.T, servers *Servers, arguments string) (*laraveltest.CommandResult, []string, []string, map[string]any) {
	t.Helper()

	var args, env []string
	var cfg map[string]any
	run := runInspector
	runInspector = func(_ context.Context, _ *console.Console, environment []string, arguments ...string) error {
		args, env = arguments, environment
		data, err := os.ReadFile(arguments[slices.Index(arguments, "--config")+1])
		if err != nil {
			return err
		}
		return json.Unmarshal(data, &cfg)
	}
	t.Cleanup(func() { runInspector = run })

	app := laraveltest.New(t, laravel.Options{Packages: []laravel.Package{servers}},
		laraveltest.Env(map[string]string{"APP_URL": "https://app.example.test"}))
	res := app.Command("mcp:inspector " + arguments)

	return res, args, env, cfg
}

func TestTheInspectorRunsLocalServersThroughMcpStart(t *testing.T) {
	server := &Server{Name: "Weather"}
	res, args, env, cfg := inspected(t, New(Local("weather", server), Web("/mcp/weather", server)), "weather --host 0.0.0.0 --port 6300")

	res.AssertSuccessful().AssertErrorOutputContains("STDIO")
	equal(t, args[0], "@modelcontextprotocol/inspector")
	equal(t, args[len(args)-2:], []string{"--server", "weather"})
	equal(t, env, []string{"HOST=0.0.0.0", "CLIENT_PORT=6300"})
	local := cfg["mcpServers"].(map[string]any)["weather"].(map[string]any)
	equal(t, local["type"], "stdio")
	equal(t, local["args"], []any{"mcp:start", "weather"})
	equal(t, local["protocolEra"], "modern")
}

func TestTheInspectorConnectsToWebServersOverHTTP(t *testing.T) {
	server := &Server{Name: "Weather"}
	servers := New(Local("weather", server), Web("/mcp/weather", server))

	_, _, env, cfg := inspected(t, servers, "/mcp/weather")
	web := cfg["mcpServers"].(map[string]any)["mcp-weather"].(map[string]any)
	equal(t, web, map[string]any{"type": "http", "url": "https://app.example.test/mcp/weather", "protocolEra": "modern"})
	equal(t, env, []string{"NODE_TLS_REJECT_UNAUTHORIZED=0"})

	_, args, _, cfg := inspected(t, servers, "http://localhost:8000/mcp/other")
	equal(t, cfg["mcpServers"].(map[string]any)["localhost:8000-mcp-other"].(map[string]any)["url"], "http://localhost:8000/mcp/other")
	equal(t, args[len(args)-1], "localhost:8000-mcp-other")
}

func TestTheInspectorPicksTheOnlyServer(t *testing.T) {
	_, _, _, cfg := inspected(t, New(Local("weather", &Server{Name: "Weather"})), "anything")

	if _, ok := cfg["mcpServers"].(map[string]any)["weather"]; !ok {
		t.Errorf("got %v", cfg)
	}
}

func TestTheInspectorNamesTheServersThereAre(t *testing.T) {
	server := &Server{Name: "Weather"}
	res, args, _, _ := inspected(t, New(Local("weather", server), Web("/mcp/weather", server)), "nope")

	res.AssertFailed().AssertErrorOutputContains("Registered: weather, /mcp/weather.")
	if args != nil {
		t.Errorf("the Inspector ran with %v", args)
	}
}

func TestWebRoutesAreNamed(t *testing.T) {
	for path, want := range map[string]string{
		"/mcp/weather":          "mcp.weather",
		"/ai/weather":           "mcp.ai.weather",
		"/":                     "mcp",
		"/mcp/{tenant}/weather": "mcp.tenant.weather",
	} {
		if got := routeName(path); got != want {
			t.Errorf("%s is named %s, want %s", path, got, want)
		}
	}
}

func equal(t *testing.T, got, want any) {
	t.Helper()

	encodedGot, _ := json.Marshal(got, json.Deterministic(true))
	encodedWant, _ := json.Marshal(want, json.Deterministic(true))
	if string(encodedGot) != string(encodedWant) {
		t.Errorf("got %s, want %s", encodedGot, encodedWant)
	}
}

func TestLocalHandlesAreOneWord(t *testing.T) {
	if err := New(Local("two words", &Server{Name: "x"})).check(); err == nil || !strings.Contains(err.Error(), "must be one word") {
		t.Errorf("got %v", err)
	}
}
