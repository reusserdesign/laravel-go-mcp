package interop

// The official SDK's client, against laravel-go-mcp's server.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"go.laravel.com/web"

	"github.com/reusserdesign/laravel-go-mcp/interop/everything"
)

// ourServer is a way of reaching the everything server.
type ourServer struct {
	name      string
	transport func(t *testing.T) sdk.Transport
}

var ourServers = []ourServer{
	{"streamable-http", func(t *testing.T) sdk.Transport {
		return &sdk.StreamableClientTransport{Endpoint: serveOurs(t, oursOptions{})}
	}},
	{"stdio-pipes", func(t *testing.T) sdk.Transport {
		reader, writer := oursOverPipes(t)
		return &sdk.IOTransport{Reader: reader, Writer: writer}
	}},
	{"stdio-subprocess", func(t *testing.T) sdk.Transport {
		command, args, env := subprocess("ours")
		cmd := exec.Command(command, args...)
		cmd.Env = os.Environ()
		for k, v := range env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		return &sdk.CommandTransport{Command: cmd}
	}},
}

func connectSDK(t *testing.T, transport sdk.Transport, version string, options *sdk.ClientOptions) *sdk.ClientSession {
	t.Helper()

	c := sdk.NewClient(&sdk.Implementation{Name: "interop-sdk-client", Version: "1.0.0"}, options)
	session, err := c.Connect(testContext(t), transport, &sdk.ClientSessionOptions{ProtocolVersion: version})
	if err != nil {
		t.Fatalf("connect at %s: %v", version, err)
	}
	t.Cleanup(func() { _ = session.Close() })

	return session
}

func TestSDKClientNegotiatesEveryVersion(t *testing.T) {
	cases := []struct {
		requested string
		settled   string
	}{
		{"2026-07-28", "2026-07-28"}, // server/discover, stateless
		{"2025-11-25", "2025-11-25"},
		{"2025-06-18", "2025-06-18"},
		{"2025-03-26", "2025-03-26"},
		// The SDK still speaks 2024-11-05, which the server doesn't. The
		// server offers its latest legacy version instead, as the spec says,
		// and the SDK accepts it.
		{"2024-11-05", "2025-11-25"},
	}

	for _, server := range ourServers {
		for _, c := range cases {
			t.Run(server.name+"/"+c.requested, func(t *testing.T) {
				session := connectSDK(t, server.transport(t), c.requested, nil)

				result := session.InitializeResult()
				if result.ProtocolVersion != c.settled {
					t.Fatalf("settled on %q, want %q", result.ProtocolVersion, c.settled)
				}
				if result.ServerInfo == nil || result.ServerInfo.Name != "mcp-conformance-test-server" || result.ServerInfo.Version != "1.0.0" {
					t.Fatalf("server info = %+v", result.ServerInfo)
				}
				if result.Instructions != "A server for conformance and interop tests." {
					t.Fatalf("instructions = %q", result.Instructions)
				}
				caps := result.Capabilities
				if caps == nil || caps.Tools == nil || caps.Resources == nil || caps.Prompts == nil || caps.Completions == nil {
					t.Fatalf("capabilities = %+v", caps)
				}
			})
		}
	}
}

// sdkCase is one exchange the SDK client has with the server.
type sdkCase struct {
	name string
	run  func(t *testing.T, ctx context.Context, s *sdkSession)
}

// sdkSession is a connected SDK client with the notifications it received.
type sdkSession struct {
	*sdk.ClientSession
	version string

	mu       sync.Mutex
	progress []*sdk.ProgressNotificationParams
	logs     []*sdk.LoggingMessageParams
}

func callText(t *testing.T, ctx context.Context, s *sdkSession, name string, arguments map[string]any) *sdk.CallToolResult {
	t.Helper()

	result, err := s.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: arguments})
	if err != nil {
		t.Fatalf("call %s: %v", name, err)
	}

	return result
}

func textOf(t *testing.T, content sdk.Content) string {
	t.Helper()

	text, ok := content.(*sdk.TextContent)
	if !ok {
		t.Fatalf("content is %T, want text", content)
	}

	return text.Text
}

func wantRPCError(t *testing.T, err error, code int64) {
	t.Helper()

	var rpcErr *jsonrpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != code {
		t.Fatalf("error = %v, want JSON-RPC error %d", err, code)
	}
}

var sdkCases = []sdkCase{
	{"tools/list", func(t *testing.T, ctx context.Context, s *sdkSession) {
		result, err := s.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		var add *sdk.Tool
		for _, tool := range result.Tools {
			if tool.Name == "add_numbers" {
				add = tool
			}
		}
		if add == nil {
			t.Fatalf("add_numbers isn't listed in %d tools", len(result.Tools))
		}
		if add.Annotations == nil || !add.Annotations.ReadOnlyHint || !add.Annotations.IdempotentHint {
			t.Fatalf("annotations = %+v", add.Annotations)
		}
		schema, _ := json.Marshal(add.InputSchema)
		output, _ := json.Marshal(add.OutputSchema)
		if !strings.Contains(string(schema), `"a"`) || !strings.Contains(string(output), `"sum"`) {
			t.Fatalf("schemas = %s, %s", schema, output)
		}
	}},
	{"tools/call text", func(t *testing.T, ctx context.Context, s *sdkSession) {
		result := callText(t, ctx, s, "test_simple_text", nil)
		if result.IsError || textOf(t, result.Content[0]) != "This is a simple text response for testing." {
			t.Fatalf("result = %+v", result)
		}
	}},
	{"tools/call image and audio", func(t *testing.T, ctx context.Context, s *sdkSession) {
		image, ok := callText(t, ctx, s, "test_image_content", nil).Content[0].(*sdk.ImageContent)
		if !ok || image.MIMEType != "image/png" || string(image.Data) != string(everything.Image()) {
			t.Fatalf("image = %+v", image)
		}
		audio, ok := callText(t, ctx, s, "test_audio_content", nil).Content[0].(*sdk.AudioContent)
		if !ok || audio.MIMEType != "audio/wav" || string(audio.Data) != string(everything.Audio()) {
			t.Fatalf("audio = %+v", audio)
		}
	}},
	{"tools/call embedded resource and mixed content", func(t *testing.T, ctx context.Context, s *sdkSession) {
		embedded, ok := callText(t, ctx, s, "test_embedded_resource", nil).Content[0].(*sdk.EmbeddedResource)
		if !ok || embedded.Resource.URI != "test://embedded-resource" || embedded.Resource.Text != "This is an embedded resource" {
			t.Fatalf("embedded = %+v", embedded)
		}
		mixed := callText(t, ctx, s, "test_multiple_content_types", nil).Content
		if len(mixed) != 3 {
			t.Fatalf("got %d blocks", len(mixed))
		}
		if _, ok := mixed[1].(*sdk.ImageContent); !ok {
			t.Fatalf("second block is %T", mixed[1])
		}
		if _, ok := mixed[2].(*sdk.EmbeddedResource); !ok {
			t.Fatalf("third block is %T", mixed[2])
		}
	}},
	{"tools/call structured output", func(t *testing.T, ctx context.Context, s *sdkSession) {
		result := callText(t, ctx, s, "add_numbers", map[string]any{"a": 2, "b": 3})
		structured, _ := result.StructuredContent.(map[string]any)
		// The SDK decodes numbers as json.Number.
		if result.IsError || fmt.Sprint(structured["sum"]) != "5" {
			t.Fatalf("structured content = %#v", result.StructuredContent)
		}
		var mirrored map[string]any
		if err := json.Unmarshal([]byte(textOf(t, result.Content[0])), &mirrored); err != nil || mirrored["sum"] != float64(5) {
			t.Fatalf("text doesn't mirror the structured content: %v", err)
		}
	}},
	{"tools/call error result", func(t *testing.T, ctx context.Context, s *sdkSession) {
		result := callText(t, ctx, s, "test_error_handling", nil)
		if !result.IsError || textOf(t, result.Content[0]) != "This tool intentionally returns an error for testing" {
			t.Fatalf("result = %+v", result)
		}
		result = callText(t, ctx, s, "failing", nil)
		if !result.IsError || textOf(t, result.Content[0]) != "The record was not found." {
			t.Fatalf("result = %+v", result)
		}
	}},
	{"tools/call validation error", func(t *testing.T, ctx context.Context, s *sdkSession) {
		result := callText(t, ctx, s, "add_numbers", map[string]any{"a": 5000, "b": 1})
		if !result.IsError || textOf(t, result.Content[0]) != "The a argument may not be greater than 1000." {
			t.Fatalf("result = %+v", result)
		}
	}},
	{"tools/call unknown tool", func(t *testing.T, ctx context.Context, s *sdkSession) {
		_, err := s.CallTool(ctx, &sdk.CallToolParams{Name: "nope", Arguments: map[string]any{}})
		wantRPCError(t, err, jsonrpc.CodeInvalidParams)
	}},
	{"tools/call mirrored Mcp-Param header", func(t *testing.T, ctx context.Context, s *sdkSession) {
		// Over HTTP at 2026-07-28 the SDK sends Mcp-Param-City and the
		// server rejects the call unless it matches the argument.
		result := callText(t, ctx, s, "weather", map[string]any{"city": "São Paulo"})
		if result.IsError || textOf(t, result.Content[0]) != "The weather in São Paulo is sunny." {
			t.Fatalf("result = %+v", result)
		}
		result = callText(t, ctx, s, "test_x_mcp_header", map[string]any{"region": "us-west1", "level": 2})
		if textOf(t, result.Content[0]) != "region=us-west1" {
			t.Fatalf("result = %+v", result)
		}
	}},
	{"resources/list and read", func(t *testing.T, ctx context.Context, s *sdkSession) {
		list, err := s.ListResources(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		var uris []string
		for _, resource := range list.Resources {
			uris = append(uris, resource.URI)
		}
		for _, want := range []string{"test://static-text", "test://static-binary", "test://watched-resource"} {
			if !slices.Contains(uris, want) {
				t.Fatalf("%s isn't listed in %v", want, uris)
			}
		}

		text, err := s.ReadResource(ctx, &sdk.ReadResourceParams{URI: "test://static-text"})
		if err != nil || text.Contents[0].Text != "This is the content of the static text resource." || text.Contents[0].MIMEType != "text/plain" {
			t.Fatalf("text = %+v, %v", text, err)
		}
		binary, err := s.ReadResource(ctx, &sdk.ReadResourceParams{URI: "test://static-binary"})
		if err != nil || string(binary.Contents[0].Blob) != string(everything.Image()) || binary.Contents[0].MIMEType != "image/png" {
			t.Fatalf("binary = %+v, %v", binary, err)
		}
	}},
	{"resources/templates/list and read", func(t *testing.T, ctx context.Context, s *sdkSession) {
		templates, err := s.ListResourceTemplates(ctx, nil)
		if err != nil || len(templates.ResourceTemplates) != 1 || templates.ResourceTemplates[0].URITemplate != "test://template/{id}/data" {
			t.Fatalf("templates = %+v, %v", templates, err)
		}
		read, err := s.ReadResource(ctx, &sdk.ReadResourceParams{URI: "test://template/42/data"})
		if err != nil || !strings.Contains(read.Contents[0].Text, `"id": "42"`) || read.Contents[0].URI != "test://template/42/data" {
			t.Fatalf("read = %+v, %v", read, err)
		}
	}},
	{"resources/read unknown resource", func(t *testing.T, ctx context.Context, s *sdkSession) {
		_, err := s.ReadResource(ctx, &sdk.ReadResourceParams{URI: "test://nope"})
		// SEP-2164 (2026-07-28) makes a missing resource -32602; earlier
		// versions used -32002, which the server doesn't distinguish.
		wantRPCError(t, err, jsonrpc.CodeInvalidParams)
	}},
	{"prompts/list and get", func(t *testing.T, ctx context.Context, s *sdkSession) {
		list, err := s.ListPrompts(ctx, nil)
		if err != nil || len(list.Prompts) != 4 {
			t.Fatalf("prompts = %+v, %v", list, err)
		}
		simple, err := s.GetPrompt(ctx, &sdk.GetPromptParams{Name: "test_simple_prompt"})
		if err != nil || textOf(t, simple.Messages[0].Content) != "This is a simple prompt for testing." || simple.Messages[0].Role != "user" {
			t.Fatalf("simple = %+v, %v", simple, err)
		}
		withArgs, err := s.GetPrompt(ctx, &sdk.GetPromptParams{Name: "test_prompt_with_arguments", Arguments: map[string]string{"arg1": "a", "arg2": "b"}})
		if err != nil || textOf(t, withArgs.Messages[0].Content) != "Prompt with arguments: arg1='a', arg2='b'" {
			t.Fatalf("with arguments = %+v, %v", withArgs, err)
		}
		embedded, err := s.GetPrompt(ctx, &sdk.GetPromptParams{Name: "test_prompt_with_embedded_resource", Arguments: map[string]string{"resourceUri": "test://doc"}})
		if err != nil {
			t.Fatal(err)
		}
		if resource, ok := embedded.Messages[0].Content.(*sdk.EmbeddedResource); !ok || resource.Resource.URI != "test://doc" {
			t.Fatalf("embedded = %+v", embedded.Messages[0].Content)
		}
		image, err := s.GetPrompt(ctx, &sdk.GetPromptParams{Name: "test_prompt_with_image"})
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := image.Messages[0].Content.(*sdk.ImageContent); !ok {
			t.Fatalf("image = %+v", image.Messages[0].Content)
		}
	}},
	{"completion/complete", func(t *testing.T, ctx context.Context, s *sdkSession) {
		prompt, err := s.Complete(ctx, &sdk.CompleteParams{
			Ref:      &sdk.CompleteReference{Type: "ref/prompt", Name: "test_prompt_with_arguments"},
			Argument: sdk.CompleteParamsArgument{Name: "arg1", Value: "al"},
		})
		if err != nil || !slices.Equal(prompt.Completion.Values, []string{"alpha", "alpine"}) {
			t.Fatalf("prompt completion = %+v, %v", prompt, err)
		}
		template, err := s.Complete(ctx, &sdk.CompleteParams{
			Ref:      &sdk.CompleteReference{Type: "ref/resource", URI: "test://template/{id}/data"},
			Argument: sdk.CompleteParamsArgument{Name: "id", Value: "4"},
		})
		if err != nil || !slices.Equal(template.Completion.Values, []string{"42"}) {
			t.Fatalf("template completion = %+v, %v", template, err)
		}
	}},
	{"progress notifications", func(t *testing.T, ctx context.Context, s *sdkSession) {
		params := &sdk.CallToolParams{Name: "test_tool_with_progress", Arguments: map[string]any{}}
		params.SetProgressToken("progress-7")
		result, err := s.CallTool(ctx, params)
		if err != nil || textOf(t, result.Content[0]) != "progress-7" {
			t.Fatalf("result = %+v, %v", result, err)
		}
		// The SDK hands notifications to their handlers asynchronously, so
		// they may land just after the result.
		waitFor(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return len(s.progress) >= 3 })
		s.mu.Lock()
		defer s.mu.Unlock()
		var steps []float64
		for _, p := range s.progress {
			if p.ProgressToken != "progress-7" || p.Total != 100 {
				t.Fatalf("progress = %+v", p)
			}
			steps = append(steps, p.Progress)
		}
		if !slices.Equal(steps, []float64{0, 50, 100}) {
			t.Fatalf("progress steps = %v", steps)
		}
	}},
	{"log notifications", func(t *testing.T, ctx context.Context, s *sdkSession) {
		callText(t, ctx, s, "test_tool_with_logging", nil)
		waitFor(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return len(s.logs) >= 3 })
		s.mu.Lock()
		defer s.mu.Unlock()
		if len(s.logs) != 3 || s.logs[0].Data != "Tool execution started" {
			t.Fatalf("logs = %+v", s.logs)
		}
	}},
	{"ping or discover", func(t *testing.T, ctx context.Context, s *sdkSession) {
		if s.version == "2026-07-28" {
			// 2026-07-28 has no ping; server/discover stands in for it.
			discovered, err := s.Discover(ctx, nil)
			if err != nil || !slices.Contains(discovered.SupportedVersions, "2026-07-28") {
				t.Fatalf("discover = %+v, %v", discovered, err)
			}
			return
		}
		if err := s.Ping(ctx, nil); err != nil {
			t.Fatal(err)
		}
	}},
	{"skills", func(t *testing.T, ctx context.Context, s *sdkSession) {
		extensions := s.InitializeResult().Capabilities.Extensions
		if _, ok := extensions["io.modelcontextprotocol/skills"]; !ok {
			t.Fatalf("extensions = %v", extensions)
		}
		list, err := sdk.CallCustomMethod[*skillsParams, *skillsResult](ctx, s.ClientSession, "skills/list", &skillsParams{})
		if err != nil || len(list.Skills) != 1 {
			t.Fatalf("skills/list = %+v, %v", list, err)
		}
		skill := list.Skills[0]
		if skill.URI != "skill://weather-report/SKILL.md" || skill.Frontmatter["name"] != "weather-report" {
			t.Fatalf("skill = %+v", skill)
		}
		got, err := sdk.CallCustomMethod[*skillsParams, *skillsResult](ctx, s.ClientSession, "skills/get", &skillsParams{URI: skill.URI})
		if err != nil || got.Skill == nil || got.Skill.URI != skill.URI {
			t.Fatalf("skills/get = %+v, %v", got, err)
		}
		file, err := s.ReadResource(ctx, &sdk.ReadResourceParams{URI: skill.URI})
		if err != nil || !strings.Contains(file.Contents[0].Text, "Call weather for each city") {
			t.Fatalf("SKILL.md = %+v, %v", file, err)
		}
	}},
}

// skillsParams and skillsResult are the wire form of skills/list and
// skills/get. SDK v1.9.0 has no skills extension package (it's unreleased),
// so the test sends them as custom methods.
type skillsParams struct {
	sdk.ParamsBase
	Cursor string `json:"cursor,omitempty"`
	URI    string `json:"uri,omitempty"`
}

type skillEntry struct {
	URI         string         `json:"uri"`
	Frontmatter map[string]any `json:"frontmatter"`
	Resources   any            `json:"resources"`
}

type skillsResult struct {
	sdk.ResultBase
	Skills []*skillEntry `json:"skills"`
	Skill  *skillEntry   `json:"skill"`
}

func TestSDKClientUsesOurServer(t *testing.T) {
	for _, server := range ourServers {
		for _, version := range []string{"2026-07-28", "2025-11-25", "2025-06-18"} {
			t.Run(server.name+"/"+version, func(t *testing.T) {
				s := &sdkSession{version: version}
				options := &sdk.ClientOptions{
					ProgressNotificationHandler: func(_ context.Context, req *sdk.ProgressNotificationClientRequest) {
						s.mu.Lock()
						s.progress = append(s.progress, req.Params)
						s.mu.Unlock()
					},
					LoggingMessageHandler: func(_ context.Context, req *sdk.LoggingMessageRequest) {
						s.mu.Lock()
						s.logs = append(s.logs, req.Params)
						s.mu.Unlock()
					},
				}
				client := sdk.NewClient(&sdk.Implementation{Name: "interop-sdk-client", Version: "1.0.0"}, options)
				if err := sdk.AddSendingCustomMethod[*skillsParams, *skillsResult](client, "skills/list"); err != nil {
					t.Fatal(err)
				}
				if err := sdk.AddSendingCustomMethod[*skillsParams, *skillsResult](client, "skills/get"); err != nil {
					t.Fatal(err)
				}
				session, err := client.Connect(testContext(t), server.transport(t), &sdk.ClientSessionOptions{ProtocolVersion: version})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = session.Close() })
				s.ClientSession = session

				for _, c := range sdkCases {
					t.Run(c.name, func(t *testing.T) {
						s.mu.Lock()
						s.progress, s.logs = nil, nil
						s.mu.Unlock()
						c.run(t, testContext(t), s)
					})
				}
			})
		}
	}
}

func TestSDKClientPagesThroughOurServer(t *testing.T) {
	for _, version := range []string{"2026-07-28", "2025-11-25"} {
		t.Run(version, func(t *testing.T) {
			ctx := testContext(t)
			session := connectSDK(t, &sdk.StreamableClientTransport{Endpoint: serveOurs(t, oursOptions{pageSize: 2})}, version, nil)

			first, err := session.ListTools(ctx, nil)
			if err != nil || len(first.Tools) != 2 || first.NextCursor == "" {
				t.Fatalf("first page = %d tools, cursor %q, %v", len(first.Tools), first.NextCursor, err)
			}
			second, err := session.ListTools(ctx, &sdk.ListToolsParams{Cursor: first.NextCursor})
			if err != nil || len(second.Tools) != 2 || second.Tools[0].Name == first.Tools[0].Name {
				t.Fatalf("second page = %+v, %v", second, err)
			}

			var names []string
			for tool, err := range session.Tools(ctx, nil) {
				if err != nil {
					t.Fatal(err)
				}
				names = append(names, tool.Name)
			}
			if want := len(everything.Server(0).Tools); len(names) != want {
				t.Fatalf("listed %d tools across pages, want %d", len(names), want)
			}

			_, err = session.ListTools(ctx, &sdk.ListToolsParams{Cursor: "not-a-cursor"})
			wantRPCError(t, err, jsonrpc.CodeInvalidParams)
		})
	}
}

func TestSDKClientAuthorizesWithOurServer(t *testing.T) {
	const token = "interop-token"
	as := newAuthServer(t, token)
	endpoint := serveOurs(t, oursOptions{
		env:        map[string]string{"MCP_AUTHORIZATION_SERVERS": as.URL, "MCP_SCOPES": "mcp:use"},
		middleware: []web.Middleware{everything.RequireToken(token)},
	})
	ctx := testContext(t)

	t.Run("challenge and protected resource metadata", func(t *testing.T) {
		res, err := http.Post(endpoint, "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusUnauthorized {
			t.Fatalf("status = %d", res.StatusCode)
		}
		challenges, err := oauthex.ParseWWWAuthenticate(res.Header.Values("WWW-Authenticate"))
		if err != nil || len(challenges) != 1 || !strings.EqualFold(challenges[0].Scheme, "bearer") {
			t.Fatalf("challenges = %+v, %v", challenges, err)
		}
		metadataURL := challenges[0].Params["resource_metadata"]
		if challenges[0].Params["scope"] != "mcp:use" || metadataURL == "" {
			t.Fatalf("challenge = %+v", challenges[0])
		}

		metadata, err := oauthex.GetProtectedResourceMetadata(ctx, metadataURL, endpoint, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(metadata.AuthorizationServers, []string{as.URL}) || !slices.Equal(metadata.ScopesSupported, []string{"mcp:use"}) {
			t.Fatalf("metadata = %+v", metadata)
		}
	})

	t.Run("authorization code flow with PKCE and dynamic registration", func(t *testing.T) {
		handler, err := auth.NewAuthorizationCodeHandler(&auth.AuthorizationCodeHandlerConfig{
			RedirectURL: "http://localhost:3000/callback",
			DynamicClientRegistrationConfig: &auth.DynamicClientRegistrationConfig{
				Metadata: &oauthex.ClientRegistrationMetadata{RedirectURIs: []string{"http://localhost:3000/callback"}},
			},
			AuthorizationCodeFetcher: func(ctx context.Context, args *auth.AuthorizationArgs) (*auth.AuthorizationResult, error) {
				query, err := approve(ctx, args.URL)
				if err != nil {
					return nil, err
				}
				return &auth.AuthorizationResult{Code: query.Get("code"), State: query.Get("state")}, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}

		for _, version := range []string{"2026-07-28", "2025-11-25"} {
			session := connectSDK(t, &sdk.StreamableClientTransport{Endpoint: endpoint, OAuthHandler: handler}, version, nil)
			result := callText(t, ctx, &sdkSession{ClientSession: session}, "test_simple_text", nil)
			if result.IsError {
				t.Fatalf("%s: result = %+v", version, result)
			}
		}

		as.mu.Lock()
		defer as.mu.Unlock()
		if len(as.registered) == 0 || len(as.exchanged) == 0 {
			t.Fatalf("registered %d clients and exchanged %d codes", len(as.registered), len(as.exchanged))
		}
		authorized := as.authorized[0]
		if authorized.Get("resource") != endpoint || authorized.Get("scope") != "mcp:use" {
			t.Fatalf("authorization request = %v", authorized)
		}
		if as.exchanged[0].Get("resource") != endpoint {
			t.Fatalf("token request = %v", as.exchanged[0])
		}
	})
}
