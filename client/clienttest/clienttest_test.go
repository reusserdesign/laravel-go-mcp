package clienttest_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/laraveltest"

	mcp "github.com/reusserdesign/laravel-go-mcp"
	"github.com/reusserdesign/laravel-go-mcp/client"
	"github.com/reusserdesign/laravel-go-mcp/client/clienttest"
)

// spy records the failures assertions report.
type spy struct {
	testing.TB
	failures []string
}

func (s *spy) Helper() {}

func (s *spy) Errorf(format string, args ...any) {
	s.failures = append(s.failures, fmt.Sprintf(format, args...))
}

type EchoTool struct{}

func (EchoTool) Description() string { return "Echoes." }

func (EchoTool) Handle(r *mcp.Request) (*mcp.Response, error) {
	return mcp.Text(fmt.Sprint(r.Get("text"))), nil
}

func server() *mcp.Server {
	return &mcp.Server{Name: "Echo", Tools: []mcp.Tool{EchoTool{}}}
}

func appContext(t *testing.T) context.Context {
	return laraveltest.New(t, laravel.Options{}).Context()
}

func TestServeConnectsAClientToARealServer(t *testing.T) {
	transport := clienttest.Serve(t, appContext(t), server())
	c := transport.Client()

	result, err := c.CallTool(context.Background(), "echo", map[string]any{"text": "hello", "count": 2})
	if err != nil || result.Text() != "hello" {
		t.Fatalf("unexpected result %v, %v", result, err)
	}

	transport.AssertSent("server/discover").
		AssertSentTimes("tools/call", 1).
		AssertNotSent("initialize").
		AssertCalledTool("echo", map[string]any{"text": "hello"}).
		AssertCalledTool("echo", map[string]any{"count": 2.0}).
		AssertCalledTool("echo", nil).
		AssertNotCalledTool("other").
		AssertHeader("tools/call", "mcp-name", "echo")

	call := transport.Sent("tools/call")[0]
	if call.Name() != "echo" || call.Arguments()["text"] != "hello" || call.ID == nil {
		t.Fatalf("unexpected request %+v", call)
	}

	transport.Reset()
	transport.AssertNothingSent()
}

func TestAssertionsReportWhatTheClientSent(t *testing.T) {
	s := &spy{TB: t}
	failing := clienttest.Serve(s, appContext(t), server())
	_, _ = failing.Client().CallTool(context.Background(), "echo", map[string]any{"text": "hi"})

	failing.AssertCalledTool("echo", map[string]any{"text": "bye"}).
		AssertCalledTool("missing", nil).
		AssertNotCalledTool("echo").
		AssertSent("prompts/list").
		AssertNotSent("tools/call").
		AssertSentTimes("tools/call", 3).
		AssertNothingSent().
		AssertHeader("tools/call", "Mcp-Name", "other").
		AssertHeader("tools/call", "X-Missing", "x").
		AssertHeader("resources/read", "Mcp-Name", "x")

	if len(s.failures) != 10 {
		t.Fatalf("expected ten failures, got %d: %q", len(s.failures), s.failures)
	}
	if want := `expected the client to call the tool "echo" with {"text":"bye"}, but it called it with {"text":"hi"}`; s.failures[0] != want {
		t.Fatalf("unexpected message %q", s.failures[0])
	}
}

func TestServeRefusesABrokenServer(t *testing.T) {
	s := &fatalSpy{spy: spy{TB: t}}
	func() {
		defer func() { _ = recover() }()
		clienttest.Serve(s, appContext(t), &mcp.Server{Name: "Broken", Tools: []mcp.Tool{EchoTool{}, EchoTool{}}})
	}()
	if !s.fatal {
		t.Fatal("expected Serve to fail the test")
	}
}

type fatalSpy struct {
	spy
	fatal bool
}

func (s *fatalSpy) Fatal(...any) {
	s.fatal = true
	panic("fatal")
}

func TestAFakeAnswersToolCalls(t *testing.T) {
	fake := clienttest.NewFake(t).
		Named("Weather", "Ask about the weather.").
		Tool("text", "Sunny.").
		Tool("failure", errors.New("The station is offline.")).
		Tool("computed", func(arguments map[string]any) any { return "Sunny in " + arguments["city"].(string) + "." }).
		Tool("raw", map[string]any{"content": []any{}, "structuredContent": map[string]any{"temp": 21}}).
		Tool("typed", &client.ToolResult{Content: []map[string]any{{"type": "text", "text": "typed"}}, StructuredContent: map[string]any{"ok": true}}).
		Tool("json", []int{1, 2}).
		Tool("nothing", nil)
	c := fake.Client()
	ctx := context.Background()

	tools, err := c.Tools(ctx)
	if err != nil || len(tools) != 7 {
		t.Fatalf("expected seven tools, got %d, %v", len(tools), err)
	}
	info, _ := c.ServerInfo(ctx)
	instructions, _ := c.Instructions(ctx)
	if info.Name != "Weather" || instructions != "Ask about the weather." {
		t.Fatalf("unexpected server %+v, %q", info, instructions)
	}

	for name, want := range map[string]string{"text": "Sunny.", "failure": "The station is offline.", "computed": "Sunny in Oslo.", "typed": "typed", "json": "[1,2]", "nothing": ""} {
		result, err := c.CallTool(ctx, name, map[string]any{"city": "Oslo"})
		if err != nil || result.Text() != want || result.IsError != (name == "failure") {
			t.Fatalf("%s: unexpected result %+v, %v", name, result, err)
		}
	}
	raw, _ := c.CallTool(ctx, "raw", nil)
	if raw.StructuredContent["temp"] != 21.0 {
		t.Fatalf("expected the raw result, got %+v", raw)
	}

	_, err = c.CallTool(ctx, "unknown", nil)
	var rpcErr *mcp.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != mcp.CodeInvalidParams {
		t.Fatalf("expected an unknown tool error, got %v", err)
	}
	fake.AssertCalledTool("computed", map[string]any{"city": "Oslo"})
}

func TestAFakeAnswersPromptsAndResources(t *testing.T) {
	c := clienttest.NewFake(t).
		Prompt("greeting", "Say hello.").
		Prompt("computed", func(arguments map[string]any) any { return "Say hello to " + arguments["name"].(string) + "." }).
		Prompt("typed", &client.PromptResult{Messages: []map[string]any{{"role": "user", "content": map[string]any{"type": "text", "text": "typed"}}}}).
		Resource("weather://guidelines", "# Guidelines").
		Resource("weather://logo", []byte("PNG")).
		Resource("weather://now", func(uri string) any { return "now at " + uri }).
		ResourceTemplate(map[string]any{"uriTemplate": "weather://cities/{city}", "name": "city"}).
		Client()
	ctx := context.Background()

	prompts, _ := c.Prompts(ctx)
	if len(prompts) != 3 {
		t.Fatalf("expected three prompts, got %d", len(prompts))
	}
	for name, want := range map[string]string{"greeting": "Say hello.", "computed": "Say hello to Ada.", "typed": "typed"} {
		result, err := c.GetPrompt(ctx, name, map[string]any{"name": "Ada"})
		if err != nil || result.Text() != want {
			t.Fatalf("%s: unexpected prompt %v, %v", name, result, err)
		}
	}

	resources, _ := c.Resources(ctx)
	if len(resources) != 3 || resources[1].MimeType != "application/octet-stream" {
		t.Fatalf("unexpected resources %+v", resources)
	}
	for uri, want := range map[string]string{"weather://guidelines": "# Guidelines", "weather://logo": "PNG", "weather://now": "now at weather://now"} {
		read, err := c.ReadResource(ctx, uri)
		if err != nil || read.Content() != want {
			t.Fatalf("%s: unexpected contents %v, %v", uri, read, err)
		}
	}
	templates, _ := c.ResourceTemplates(ctx)
	if len(templates) != 1 || templates[0].URITemplate != "weather://cities/{city}" {
		t.Fatalf("unexpected templates %+v", templates)
	}
	if _, err := c.ReadResource(ctx, "weather://missing"); err == nil {
		t.Fatal("expected a missing resource error")
	}
	if _, err := c.GetPrompt(ctx, "missing", nil); err == nil {
		t.Fatal("expected a missing prompt error")
	}
}

func TestAFakeCanFailAndOverrideMethods(t *testing.T) {
	fake := clienttest.NewFake(t).
		Fail("tools/list", &mcp.RPCError{Code: -32603, Message: "listing broke"}).
		Respond("prompts/list", map[string]any{"prompts": []any{map[string]any{"name": "scripted"}}})
	c := fake.Client()
	ctx := context.Background()

	if _, err := c.Tools(ctx); err == nil || err.Error() != "listing broke (-32603)" {
		t.Fatalf("expected the scripted failure, got %v", err)
	}
	prompts, err := c.Prompts(ctx)
	if err != nil || prompts[0].Name != "scripted" {
		t.Fatalf("expected the scripted listing, got %v, %v", prompts, err)
	}

	fake.Respond("tools/list", map[string]any{"tools": []any{}})
	if tools, err := c.Tools(ctx); err != nil || len(tools) != 0 {
		t.Fatalf("expected the failure replaced, got %v", err)
	}
}

func TestALegacyFakeConnectsThroughInitialize(t *testing.T) {
	fake := clienttest.NewFake(t).Legacy()
	c := fake.Client()

	version, err := c.ProtocolVersion(context.Background())
	if err != nil || version != "2025-11-25" {
		t.Fatalf("expected the legacy version, got %s, %v", version, err)
	}
	fake.AssertSent("initialize").AssertSent("notifications/initialized")
	if notification := fake.Sent("notifications/initialized")[0]; notification.ID != nil {
		t.Fatalf("expected a notification, got %+v", notification)
	}
}

func TestAManagerUsesAFakeForANamedClient(t *testing.T) {
	manager := client.NewManager(map[string]client.Config{"weather": {URL: "https://weather.example.com/mcp"}})
	fake := clienttest.NewFake(t).Tool("current-weather", "Sunny.")
	manager.Fake("weather", fake.Client())

	c, _ := manager.Client("weather")
	result, err := c.CallTool(context.Background(), "current-weather", map[string]any{"location": "Rome"})
	if err != nil || result.Text() != "Sunny." {
		t.Fatalf("unexpected result %v, %v", result, err)
	}
	fake.AssertCalledTool("current-weather", map[string]any{"location": "Rome"})
}

func TestHTTPClientReachesTheApplicationsOwnEndpoint(t *testing.T) {
	app := laraveltest.New(t, laravel.Options{Packages: []laravel.Package{mcp.New(mcp.Web("/mcp/echo", server()))}})
	c := client.Web("https://anything.example.com/mcp/echo", client.WithHTTPClient(clienttest.HTTPClient(app.Client)))

	result, err := c.CallTool(context.Background(), "echo", map[string]any{"text": "over HTTP"})
	if err != nil || result.Text() != "over HTTP" {
		t.Fatalf("unexpected result %v, %v", result, err)
	}

	missing := client.Web("https://anything.example.com/mcp/missing", client.WithHTTPClient(clienttest.HTTPClient(app.Client)))
	if err := missing.Connect(context.Background()); err == nil {
		t.Fatal("expected an error for a missing endpoint")
	}
}
