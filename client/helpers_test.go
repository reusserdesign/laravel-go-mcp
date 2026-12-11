package client_test

import (
	"bufio"
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/laraveltest"

	mcp "github.com/reusserdesign/laravel-go-mcp"
	"github.com/reusserdesign/laravel-go-mcp/client"
	"github.com/reusserdesign/laravel-go-mcp/client/clienttest"
)

const latest = "2026-07-28"

// stdioMode is the environment variable that makes the test binary act as
// a stdio MCP server instead of running tests.
const stdioMode = "CLIENT_TEST_STDIO_MODE"

func TestMain(m *testing.M) {
	if mode := os.Getenv(stdioMode); mode != "" {
		os.Exit(serveStdio(mode))
	}

	os.Exit(m.Run())
}

// serveStdio runs the test binary as a stdio server in one of several
// modes.
func serveStdio(mode string) int {
	switch mode {
	case "serve", "slow":
		if mode == "slow" {
			time.Sleep(time.Second)
		}
		app, err := laravel.New(laravel.Options{Env: config.NewEnv(map[string]string{"APP_ENV": "testing", "APP_NAME": "Stdio"})})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if err := mcp.ServeStdio(app.Context(context.Background()), weather(), os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	case "silent":
		_, _ = io.Copy(io.Discard, os.Stdin)
		return 0
	case "stderr":
		go func() { _, _ = io.Copy(io.Discard, os.Stdin); os.Exit(0) }()
		for {
			fmt.Fprintln(os.Stderr, "still working")
			time.Sleep(50 * time.Millisecond)
		}
	case "crash":
		fmt.Fprintln(os.Stderr, "the server could not find its configuration")
		return 3
	case "chatty":
		return chattyServer()
	}

	return 2
}

// chattyServer is a legacy server that, before answering each request, sends
// a notification, pings the client, and asks it for something it can't do,
// checking both answers.
func chattyServer() int {
	in := bufio.NewScanner(os.Stdin)
	write := func(value any) {
		encoded, _ := json.Marshal(value)
		fmt.Fprintln(os.Stdout, string(encoded))
	}
	read := func() map[string]any {
		if !in.Scan() {
			os.Exit(0)
		}
		var message map[string]any
		_ = json.Unmarshal(in.Bytes(), &message)
		return message
	}

	for {
		message := read()
		id, hasID := message["id"]
		if !hasID {
			continue
		}
		method, _ := message["method"].(string)
		if method == "server/discover" {
			write(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32601, "message": "Method not found"}})
			continue
		}

		write(map[string]any{"jsonrpc": "2.0", "method": "notifications/message", "params": map[string]any{"data": "hello"}})
		write(map[string]any{"jsonrpc": "2.0", "id": "server-ping", "method": "ping"})
		pong := read()
		write(map[string]any{"jsonrpc": "2.0", "id": "server-sampling", "method": "sampling/createMessage", "params": map[string]any{}})
		refusal := read()

		refused, _ := refusal["error"].(map[string]any)
		if _, ok := pong["result"]; !ok || pong["id"] != "server-ping" || refused["code"] != float64(-32601) {
			write(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32603, "message": "the client answered badly"}})
			continue
		}

		switch method {
		case "initialize":
			write(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{
				"protocolVersion": "2025-11-25",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "Chatty", "version": "1.0.0"},
			}})
		default:
			write(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"tools": []any{}}})
		}
	}
}

// app is an application for contexts that serve MCP servers in process.
func app(t testing.TB, packages ...laravel.Package) *laraveltest.Client {
	t.Helper()

	return laraveltest.New(t, laravel.Options{Packages: packages},
		laraveltest.Env(map[string]string{"APP_URL": "https://app.example.test", "APP_DEBUG": "false", "APP_NAME": "Weather App"}))
}

// served is a client of the weather server in process, with the transport
// that records what it sends.
func served(t testing.TB, options ...client.Option) (*client.Client, *clienttest.Transport) {
	t.Helper()

	transport := clienttest.Serve(t, app(t).Context(), weather())

	return transport.Client(options...), transport
}

func weather() *mcp.Server {
	return &mcp.Server{
		Name:         "Weather Server",
		Version:      "1.0.0",
		Instructions: "Call current-weather first.",
		PageSize:     2,
		CacheMethods: map[string]mcp.Cacheable{
			"tools/list":     mcp.CachePublic(30 * time.Second),
			"resources/read": mcp.CachePrivate(time.Minute),
		},
		Tools:     []mcp.Tool{CurrentWeatherTool{}, RegionalAlertsTool{}, EnvTool{}, FailingTool{}},
		Resources: []mcp.Resource{GuidelinesResource{}, LogoResource{}, CityResource{}},
		Prompts:   []mcp.Prompt{DescribeWeatherPrompt{}},
	}
}

type CurrentWeatherTool struct{}

func (CurrentWeatherTool) Description() string { return "The current weather at a location." }

func (CurrentWeatherTool) Schema() mcp.Schema {
	return mcp.SchemaOf[struct {
		Location string `json:"location"`
	}]()
}

func (CurrentWeatherTool) Handle(r *mcp.Request) (*mcp.Response, error) {
	return mcp.Text("The weather in " + r.String("location") + " is sunny.").
		WithStructuredContent(map[string]any{"location": r.String("location"), "sky": "sunny"}), nil
}

type RegionalAlertsTool struct{}

func (RegionalAlertsTool) Description() string { return "Weather alerts for a region." }

func (RegionalAlertsTool) Schema() mcp.Schema {
	return mcp.SchemaOf[struct {
		Region string `json:"region" header:"Region"`
	}]()
}

func (RegionalAlertsTool) Handle(r *mcp.Request) (*mcp.Response, error) {
	return mcp.Text("No alerts in " + r.String("region") + "."), nil
}

type EnvTool struct{}

func (EnvTool) Description() string { return "Reads an environment variable." }

func (EnvTool) Handle(r *mcp.Request) (*mcp.Response, error) {
	return mcp.Text(os.Getenv(r.String("name"))), nil
}

type FailingTool struct{}

func (FailingTool) Description() string { return "Always fails." }

func (FailingTool) Handle(*mcp.Request) (*mcp.Response, error) {
	return mcp.Error("The tool failed on purpose."), nil
}

type GuidelinesResource struct{}

func (GuidelinesResource) Description() string { return "How to use the tools." }
func (GuidelinesResource) URI() string         { return "weather://guidelines" }
func (GuidelinesResource) MimeType() string    { return "text/markdown" }

func (GuidelinesResource) Handle(*mcp.Request) (*mcp.Response, error) {
	return mcp.Text("# Guidelines"), nil
}

type LogoResource struct{}

func (LogoResource) Description() string { return "The logo." }
func (LogoResource) URI() string         { return "weather://logo" }
func (LogoResource) MimeType() string    { return "image/png" }

func (LogoResource) Handle(*mcp.Request) (*mcp.Response, error) {
	return mcp.Blob([]byte("PNG-BYTES")), nil
}

type CityResource struct{}

func (CityResource) Description() string { return "A city's climate." }
func (CityResource) URITemplate() string { return "weather://cities/{city}" }

func (CityResource) Handle(r *mcp.Request) (*mcp.Response, error) {
	return mcp.Text("The climate of " + r.String("city") + "."), nil
}

type DescribeWeatherPrompt struct{}

func (DescribeWeatherPrompt) Description() string { return "Describes the weather in a tone." }

func (DescribeWeatherPrompt) Arguments() []mcp.Argument {
	return []mcp.Argument{{Name: "tone", Description: "The tone.", Required: true}}
}

func (DescribeWeatherPrompt) Handle(r *mcp.Request) (*mcp.Response, error) {
	return mcp.Text("Describe the weather in a " + r.String("tone") + " tone."), nil
}

// scripted is a transport answering each request with what answer returns
// for it: a result, an error, or raw bytes.
func scripted(t testing.TB, answer func(method string, params map[string]any) any) *clienttest.Transport {
	t.Helper()

	return clienttest.NewTransport(t, context.Background(), func(_ context.Context, raw []byte, _ func([]byte) error) []byte {
		var message map[string]any
		if err := json.Unmarshal(raw, &message); err != nil {
			t.Fatalf("the client sent a message that isn't JSON: %s", raw)
		}
		id, hasID := message["id"]
		if !hasID {
			return nil
		}
		method, _ := message["method"].(string)
		params, _ := message["params"].(map[string]any)

		switch reply := answer(method, params).(type) {
		case []byte:
			return reply
		case *mcp.RPCError:
			failure := map[string]any{"code": reply.Code, "message": reply.Message}
			if reply.Data != nil {
				failure["data"] = reply.Data
			}
			return encode(t, map[string]any{"jsonrpc": "2.0", "id": id, "error": failure})
		case nil:
			return encode(t, map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{}})
		default:
			return encode(t, map[string]any{"jsonrpc": "2.0", "id": id, "result": reply})
		}
	})
}

func encode(t testing.TB, value any) []byte {
	t.Helper()

	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}

	return encoded
}

func legacyInitialize(version string) map[string]any {
	return map[string]any{
		"protocolVersion": version,
		"capabilities":    map[string]any{"tools": map[string]any{}},
		"serverInfo":      map[string]any{"name": "Legacy", "version": "2.0.0"},
		"instructions":    "Legacy instructions.",
	}
}

func modernDiscover(versions ...string) map[string]any {
	list := make([]any, len(versions))
	for i, version := range versions {
		list[i] = version
	}

	return map[string]any{
		"supportedVersions": list,
		"capabilities":      map[string]any{"tools": map[string]any{}},
		"instructions":      "Modern instructions.",
		"_meta":             map[string]any{"io.modelcontextprotocol/serverInfo": map[string]any{"name": "Modern", "version": "3.0.0"}},
	}
}

// legacyHTTPServer is a legacy Streamable HTTP server: it knows only
// initialize, starts a session there, and answers 404 to a session it
// expired.
type legacyHTTPServer struct {
	mu       sync.Mutex
	sessions map[string]bool
	next     int
	requests []*http.Request
	bodies   []map[string]any
	deleted  []string
	sse      bool
}

func newLegacyHTTPServer(t testing.TB) (*legacyHTTPServer, *httptest.Server) {
	l := &legacyHTTPServer{sessions: map[string]bool{}}
	server := httptest.NewServer(l)
	t.Cleanup(server.Close)

	return l, server
}

func (l *legacyHTTPServer) expireAll() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sessions = map[string]bool{}
}

func (l *legacyHTTPServer) methods() []string {
	l.mu.Lock()
	defer l.mu.Unlock()

	var methods []string
	for _, body := range l.bodies {
		method, _ := body["method"].(string)
		methods = append(methods, method)
	}

	return methods
}

func (l *legacyHTTPServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if r.Method == http.MethodDelete {
		l.deleted = append(l.deleted, r.Header.Get("Mcp-Session-Id"))
		delete(l.sessions, r.Header.Get("Mcp-Session-Id"))
		w.WriteHeader(http.StatusNoContent)
		return
	}

	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	l.requests = append(l.requests, r.Clone(context.Background()))
	l.bodies = append(l.bodies, body)
	method, _ := body["method"].(string)
	id, hasID := body["id"]

	reply := func(result any) {
		encoded, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
		if l.sse {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "event: message\ndata: %s\n\n", encoded)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(encoded)
	}
	failure := func(status, code int, message string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		encoded, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": message}})
		_, _ = w.Write(encoded)
	}

	if method == "initialize" {
		l.next++
		session := fmt.Sprintf("session-%d", l.next)
		l.sessions[session] = true
		w.Header().Set("MCP-Session-Id", session)
		version, _ := body["params"].(map[string]any)["protocolVersion"].(string)
		reply(legacyInitialize(version))
		return
	}

	session := r.Header.Get("Mcp-Session-Id")
	if !l.sessions[session] {
		if session == "" {
			failure(http.StatusBadRequest, -32000, "Bad Request: No valid session ID provided")
			return
		}
		http.NotFound(w, r)
		return
	}
	if !hasID {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	switch method {
	case "tools/list":
		reply(map[string]any{"tools": []any{map[string]any{"name": "legacy-tool", "inputSchema": map[string]any{"type": "object"}}}})
	case "tools/call":
		reply(map[string]any{"content": []any{map[string]any{"type": "text", "text": "legacy result"}}})
	case "ping":
		reply(map[string]any{})
	default:
		failure(http.StatusNotFound, -32601, "Method not found")
	}
}

func contains(haystack, needle string) bool { return strings.Contains(haystack, needle) }

func clienttestFake(t testing.TB) *clienttest.Fake { return clienttest.NewFake(t) }
