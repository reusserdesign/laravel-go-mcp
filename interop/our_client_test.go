package interop

// laravel-go-mcp's client, against the official SDK's server.

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"

	mcp "github.com/reusserdesign/laravel-go-mcp"
	"github.com/reusserdesign/laravel-go-mcp/client"
	"github.com/reusserdesign/laravel-go-mcp/interop/everything"
)

// sdkEndpoint is a way of reaching the SDK server.
type sdkEndpoint struct {
	name string
	http bool
	// modern says the server speaks 2026-07-28. The SDK offers it only on
	// stateless transports, so a stateful server leaves it out of
	// server/discover and settles on 2025-11-25.
	modern bool
	// client returns a client of the server with options.
	client func(t *testing.T, options ...client.Option) *client.Client
}

var sdkEndpoints = []sdkEndpoint{
	{"streamable-http-stateless", true, true, func(t *testing.T, options ...client.Option) *client.Client {
		url, _ := serveSDK(t, sdkServer(0), true, nil)
		return client.Web(url, options...)
	}},
	{"streamable-http-stateful", true, false, func(t *testing.T, options ...client.Option) *client.Client {
		url, _ := serveSDK(t, sdkServer(0), false, nil)
		return client.Web(url, options...)
	}},
	{"stdio-subprocess", false, true, func(t *testing.T, options ...client.Option) *client.Client {
		command, args, env := subprocess("sdk")
		return client.Local(command, args, append(options, client.WithEnv(env))...)
	}},
}

func newOurClient(t *testing.T, endpoint sdkEndpoint, options ...client.Option) *client.Client {
	t.Helper()

	c := endpoint.client(t, append([]client.Option{client.WithClientInfo("interop-our-client", "1.0.0")}, options...)...)
	t.Cleanup(func() { _ = c.Close() })

	return c
}

func TestOurClientNegotiatesEveryVersion(t *testing.T) {
	cases := []struct {
		name    string
		pinned  string
		settled string
	}{
		// Unpinned, the client probes server/discover first.
		{"probed", "", "2026-07-28"},
		{"2026-07-28", "2026-07-28", "2026-07-28"},
		{"2025-11-25", "2025-11-25", "2025-11-25"},
		{"2025-06-18", "2025-06-18", "2025-06-18"},
	}

	for _, endpoint := range sdkEndpoints {
		for _, c := range cases {
			t.Run(endpoint.name+"/"+c.name, func(t *testing.T) {
				ctx := testContext(t)
				ours := newOurClient(t, endpoint, client.WithProtocolVersion(c.pinned))

				settled := c.settled
				if !endpoint.modern && settled == "2026-07-28" {
					if c.pinned != "" {
						if _, err := ours.ProtocolVersion(ctx); err == nil || !strings.Contains(err.Error(), "settled on protocol version [2025-11-25]") {
							t.Fatalf("pinning 2026-07-28 = %v, want a version mismatch", err)
						}
						return
					}
					settled = "2025-11-25"
				}
				version, err := ours.ProtocolVersion(ctx)
				if err != nil || version != settled {
					t.Fatalf("settled on %q, want %q: %v", version, settled, err)
				}
				info, err := ours.ServerInfo(ctx)
				if err != nil || info.Name != "sdk-server" || info.Version != "1.9.0" {
					t.Fatalf("server info = %+v, %v", info, err)
				}
				instructions, err := ours.Instructions(ctx)
				if err != nil || instructions != "An official SDK server." {
					t.Fatalf("instructions = %q, %v", instructions, err)
				}
				capabilities, err := ours.Capabilities(ctx)
				if err != nil || capabilities["tools"] == nil || capabilities["resources"] == nil || capabilities["prompts"] == nil {
					t.Fatalf("capabilities = %v, %v", capabilities, err)
				}
				if err := ours.Ping(ctx); err != nil {
					t.Fatalf("ping: %v", err)
				}
			})
		}
	}
}

// ourCase is one exchange laravel-go-mcp's client has with the SDK server.
type ourCase struct {
	name string
	// skip, when set, is why the case can't run.
	skip string
	run  func(t *testing.T, ctx context.Context, c *client.Client, version string, overHTTP bool)
}

var ourCases = []ourCase{
	{name: "tools/list", run: func(t *testing.T, ctx context.Context, c *client.Client, _ string, _ bool) {
		tools, err := c.Tools(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, tool := range tools {
			names = append(names, tool.Name)
		}
		if !slices.Equal(names, []string{"add_numbers", "failing", "image", "progress", "weather"}) {
			t.Fatalf("tools = %v", names)
		}
		add := tools[0]
		properties, _ := add.InputSchema["properties"].(map[string]any)
		output, _ := add.OutputSchema["properties"].(map[string]any)
		if properties["a"] == nil || output["sum"] == nil {
			t.Fatalf("schemas = %v, %v", add.InputSchema, add.OutputSchema)
		}
	}},
	{name: "tools/call structured output", run: func(t *testing.T, ctx context.Context, c *client.Client, _ string, _ bool) {
		result, err := c.CallTool(ctx, "add_numbers", map[string]any{"a": 2, "b": 3})
		if err != nil || result.IsError || result.StructuredContent["sum"] != float64(5) {
			t.Fatalf("result = %+v, %v", result, err)
		}
		if !strings.Contains(result.Text(), `"sum":5`) {
			t.Fatalf("text = %q", result.Text())
		}
	}},
	{name: "tools/call errors", run: func(t *testing.T, ctx context.Context, c *client.Client, _ string, _ bool) {
		result, err := c.CallTool(ctx, "add_numbers", map[string]any{"a": 5000, "b": 1})
		if err != nil || !result.IsError || !strings.Contains(result.Text(), "may not be greater than 1000") {
			t.Fatalf("handler error = %+v, %v", result, err)
		}
		result, err = c.CallTool(ctx, "failing", map[string]any{})
		if err != nil || !result.IsError || result.Text() != "The record was not found." {
			t.Fatalf("error result = %+v, %v", result, err)
		}
		// The SDK checks arguments against the input schema, and reports a
		// mismatch as a tool error.
		result, err = c.CallTool(ctx, "add_numbers", map[string]any{"a": "two"})
		if err != nil || !result.IsError {
			t.Fatalf("invalid arguments = %+v, %v", result, err)
		}
		_, err = c.CallTool(ctx, "nope", map[string]any{})
		var rpcErr *mcp.RPCError
		if !errors.As(err, &rpcErr) || rpcErr.Code != mcp.CodeInvalidParams {
			t.Fatalf("unknown tool = %v", err)
		}
	}},
	{name: "tools/call image content", run: func(t *testing.T, ctx context.Context, c *client.Client, _ string, _ bool) {
		result, err := c.CallTool(ctx, "image", map[string]any{})
		if err != nil || len(result.Content) != 1 {
			t.Fatalf("result = %+v, %v", result, err)
		}
		image := result.Content[0]
		if image["type"] != "image" || image["mimeType"] != "image/png" || image["data"] != base64.StdEncoding.EncodeToString(everything.Image()) {
			t.Fatalf("image = %v", image)
		}
	}},
	{name: "tools/call mirrored Mcp-Param header", run: func(t *testing.T, ctx context.Context, c *client.Client, version string, overHTTP bool) {
		result, err := c.CallTool(ctx, "weather", map[string]any{"city": "Paris"})
		if err != nil || result.IsError {
			t.Fatalf("result = %+v, %v", result, err)
		}
		// Only stateless HTTP requests mirror arguments into headers.
		want := "The weather in Paris is sunny. header="
		if overHTTP && version == "2026-07-28" {
			want += "Paris"
		}
		if result.Text() != want {
			t.Fatalf("text = %q, want %q", result.Text(), want)
		}
	}},
	{name: "resources", run: func(t *testing.T, ctx context.Context, c *client.Client, _ string, _ bool) {
		resources, err := c.Resources(ctx)
		if err != nil || len(resources) != 2 || resources[0].URI != "test://guide" || resources[0].MimeType != "text/markdown" {
			t.Fatalf("resources = %+v, %v", resources, err)
		}
		text, err := c.ReadResource(ctx, "test://guide")
		if err != nil || text.Contents[0]["text"] != "# Guide" {
			t.Fatalf("text = %+v, %v", text, err)
		}
		blob, err := c.ReadResource(ctx, "test://logo")
		if err != nil || blob.Contents[0]["blob"] != base64.StdEncoding.EncodeToString(everything.Image()) {
			t.Fatalf("blob = %+v, %v", blob, err)
		}
		templates, err := c.ResourceTemplates(ctx)
		if err != nil || len(templates) != 1 || templates[0].URITemplate != "test://cities/{city}" {
			t.Fatalf("templates = %+v, %v", templates, err)
		}
		city, err := c.ReadResource(ctx, "test://cities/Paris")
		if err != nil || city.Contents[0]["text"] != "Paris is temperate." {
			t.Fatalf("city = %+v, %v", city, err)
		}
		_, err = c.ReadResource(ctx, "test://nope")
		var rpcErr *mcp.RPCError
		if !errors.As(err, &rpcErr) {
			t.Fatalf("unknown resource = %v", err)
		}
	}},
	{name: "prompts", run: func(t *testing.T, ctx context.Context, c *client.Client, _ string, _ bool) {
		prompts, err := c.Prompts(ctx)
		if err != nil || len(prompts) != 1 || prompts[0].Name != "greet" || prompts[0].Arguments[0]["name"] != "name" {
			t.Fatalf("prompts = %+v, %v", prompts, err)
		}
		result, err := c.GetPrompt(ctx, "greet", map[string]any{"name": "Taylor"})
		if err != nil || len(result.Messages) != 2 || result.Messages[0]["role"] != "assistant" || result.Text() != "You greet people.Hello, Taylor!" {
			t.Fatalf("prompt = %+v, %v", result, err)
		}
	}},
	{name: "list limit", run: func(t *testing.T, ctx context.Context, c *client.Client, _ string, _ bool) {
		tools, err := c.Tools(ctx, client.Limit(2))
		if err != nil || len(tools) != 2 {
			t.Fatalf("tools = %d, %v", len(tools), err)
		}
	}},
	{name: "completion/complete", skip: "the client package has no completion API, as laravel/mcp's Client has none"},
	{name: "progress notifications", skip: "the client package has no notification handlers; it reads past notifications to the response, as laravel/mcp's Client does"},
	{name: "skills", skip: "the client package has no skills API, as laravel/mcp's Client has none, and SDK v1.9.0 has no skills server"},
}

func TestOurClientUsesTheSDKServer(t *testing.T) {
	for _, endpoint := range sdkEndpoints {
		for _, version := range []string{"2026-07-28", "2025-11-25", "2025-06-18"} {
			t.Run(endpoint.name+"/"+version, func(t *testing.T) {
				if !endpoint.modern && version == "2026-07-28" {
					t.Skip("the SDK serves 2026-07-28 only over stateless HTTP")
				}
				ours := newOurClient(t, endpoint, client.WithProtocolVersion(version))
				if err := ours.Connect(testContext(t)); err != nil {
					t.Fatal(err)
				}

				for _, c := range ourCases {
					t.Run(c.name, func(t *testing.T) {
						if c.skip != "" {
							t.Skip(c.skip)
						}
						c.run(t, testContext(t), ours, version, endpoint.http)
					})
				}
			})
		}
	}
}

func TestOurClientPagesThroughTheSDKServer(t *testing.T) {
	for _, version := range []string{"2026-07-28", "2025-11-25"} {
		t.Run(version, func(t *testing.T) {
			url, counted := serveSDK(t, sdkServer(2), version == "2026-07-28", nil)
			ours := client.Web(url, client.WithProtocolVersion(version))
			t.Cleanup(func() { _ = ours.Close() })

			tools, err := ours.Tools(testContext(t))
			if err != nil || len(tools) != 5 {
				t.Fatalf("tools = %d, %v", len(tools), err)
			}
			if pages := counted.count("tools/list"); pages != 3 {
				t.Fatalf("listed the tools in %d pages, want 3", pages)
			}
		})
	}
}

func TestOurClientAuthorizesWithTheSDKServer(t *testing.T) {
	const token = "interop-token"
	as := newAuthServer(t, token)

	var endpoint, metadataURL string
	verify := func(_ context.Context, got string, _ *http.Request) (*auth.TokenInfo, error) {
		if got != token {
			return nil, auth.ErrInvalidToken
		}
		return &auth.TokenInfo{Scopes: []string{"mcp:use"}, Expiration: time.Now().Add(time.Hour)}, nil
	}
	mux := http.NewServeMux()
	server := httptest.NewUnstartedServer(mux)
	server.Start()
	t.Cleanup(server.Close)
	endpoint, metadataURL = server.URL+"/mcp", server.URL+"/.well-known/oauth-protected-resource/mcp"
	mux.Handle("/.well-known/oauth-protected-resource/mcp", auth.ProtectedResourceMetadataHandler(&oauthex.ProtectedResourceMetadata{
		Resource:             endpoint,
		AuthorizationServers: []string{as.URL},
		ScopesSupported:      []string{"mcp:use"},
	}))
	mcpHandler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return sdkServer(0) }, &sdk.StreamableHTTPOptions{Stateless: true})
	mux.Handle("/mcp", auth.RequireBearerToken(verify, &auth.RequireBearerTokenOptions{
		ResourceMetadataURL: metadataURL,
		Scopes:              []string{"mcp:use"},
	})(mcpHandler))

	ctx := testContext(t)
	ours := client.Web(endpoint, client.WithOAuth(client.OAuthConfig{RedirectURI: "http://localhost:3000/callback"}))
	t.Cleanup(func() { _ = ours.Close() })

	_, err := ours.Tools(ctx)
	var required *client.AuthorizationRequiredError
	if !errors.As(err, &required) {
		t.Fatalf("error = %v, want authorization required", err)
	}
	if required.ResourceMetadataURL() != metadataURL || required.Scope() != "mcp:use" {
		t.Fatalf("challenge = %+v", required.Challenge)
	}

	o, err := ours.OAuth(client.WithResourceMetadataURL(required.ResourceMetadataURL()), client.WithChallengeScope(required.Scope()))
	if err != nil {
		t.Fatal(err)
	}
	discovered, err := o.Discover(ctx)
	if err != nil || discovered.Server.Issuer != as.URL || discovered.Resource != endpoint {
		t.Fatalf("discovered = %+v, %v", discovered, err)
	}
	authorization, err := o.Authorize(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	query, err := approve(ctx, authorization.URL)
	if err != nil {
		t.Fatal(err)
	}
	tokens, err := o.Exchange(ctx, authorization.Pending, query)
	if err != nil || tokens.AccessToken != token {
		t.Fatalf("tokens = %+v, %v", tokens, err)
	}
	ours.Transport().(*client.HTTPTransport).SetToken(tokens.AccessToken)

	tools, err := ours.Tools(ctx)
	if err != nil || len(tools) != 5 {
		t.Fatalf("tools = %d, %v", len(tools), err)
	}

	as.mu.Lock()
	defer as.mu.Unlock()
	if len(as.registered) != 1 {
		t.Fatalf("registered %d clients", len(as.registered))
	}
	if got := as.authorized[0]; got.Get("resource") != endpoint || got.Get("scope") != "mcp:use" || got.Get("code_challenge_method") != "S256" {
		t.Fatalf("authorization request = %v", got)
	}
	if got := as.exchanged[0]; got.Get("resource") != endpoint || got.Get("code_verifier") == "" {
		t.Fatalf("token request = %v", got)
	}
}
