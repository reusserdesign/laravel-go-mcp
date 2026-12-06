package client_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	mcp "github.com/reusserdesign/laravel-go-mcp"
	"github.com/reusserdesign/laravel-go-mcp/client"
)

func names(tools []*client.Tool) []string {
	var all []string
	for _, tool := range tools {
		all = append(all, tool.Name)
	}

	return all
}

func TestItListsEveryPageOfTools(t *testing.T) {
	c, transport := served(t)

	tools, err := c.Tools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"current-weather", "regional-alerts", "env", "failing"}; !slices.Equal(names(tools), want) {
		t.Fatalf("expected %v, got %v", want, names(tools))
	}
	transport.AssertSentTimes("tools/list", 2)
	if tools[0].Description != "The current weather at a location." || tools[0].InputSchema["type"] != "object" {
		t.Fatalf("unexpected tool %+v", tools[0])
	}
}

func TestALimitStopsListing(t *testing.T) {
	c, transport := served(t)
	ctx := context.Background()

	tools, err := c.Tools(ctx, client.Limit(1))
	if err != nil || len(tools) != 1 {
		t.Fatalf("expected one tool, got %v, %v", names(tools), err)
	}
	transport.AssertSentTimes("tools/list", 1)

	none, err := c.Tools(ctx, client.Limit(0))
	if err != nil || len(none) != 0 {
		t.Fatalf("expected no tools, got %v, %v", names(none), err)
	}
	transport.AssertSentTimes("tools/list", 1)

	if _, err := c.Tools(ctx, client.Limit(-1)); err == nil || err.Error() != "Tool list limit must be greater than or equal to zero." {
		t.Fatalf("expected a limit error, got %v", err)
	}
}

func TestItFailsOnARepeatedCursor(t *testing.T) {
	c := scripted(t, func(method string, _ map[string]any) any {
		if method == "server/discover" {
			return modernDiscover(latest)
		}
		return map[string]any{"tools": []any{}, "nextCursor": "same"}
	}).Client()

	_, err := c.Tools(context.Background())
	if err == nil || err.Error() != "Repeated tools/list cursor [same] received from server." {
		t.Fatalf("expected a repeated cursor error, got %v", err)
	}
}

func TestItFailsOnMalformedListings(t *testing.T) {
	for name, page := range map[string]map[string]any{
		"no list":        {"tools": "nope"},
		"not an object":  {"tools": []any{"nope"}},
		"no name":        {"tools": []any{map[string]any{"description": "nameless"}}},
		"bad cursor":     {"tools": []any{}, "nextCursor": 5},
		"schema type":    {"tools": []any{map[string]any{"name": "x", "inputSchema": "nope"}}},
		"title not text": {"tools": []any{map[string]any{"name": "x", "title": 1}}},
	} {
		t.Run(name, func(t *testing.T) {
			c := scripted(t, func(method string, _ map[string]any) any {
				if method == "server/discover" {
					return modernDiscover(latest)
				}
				return page
			}).Client()

			_, err := c.Tools(context.Background())
			var clientErr *client.ClientError
			if !errors.As(err, &clientErr) {
				t.Fatalf("expected a client error, got %v", err)
			}
		})
	}
}

func TestItCallsToolsAndReadsTheirResults(t *testing.T) {
	c, _ := served(t)

	result, err := c.CallTool(context.Background(), "current-weather", map[string]any{"location": "Paris"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Text() != "The weather in Paris is sunny." || result.String() != result.Text() || result.IsError {
		t.Fatalf("unexpected result %+v", result)
	}
	if result.StructuredContent["sky"] != "sunny" {
		t.Fatalf("expected structured content, got %v", result.StructuredContent)
	}

	failed, err := c.CallTool(context.Background(), "failing", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !failed.IsError || failed.Text() != "The tool failed on purpose." {
		t.Fatalf("expected a tool error, got %+v", failed)
	}
}

func TestAListedToolCallsThroughItsClientWithMirroredHeaders(t *testing.T) {
	c, transport := served(t)
	ctx := context.Background()

	tool, err := c.Tool(ctx, "regional-alerts")
	if err != nil {
		t.Fatal(err)
	}
	if parameters := tool.MirroredParameters(); len(parameters) != 1 || parameters[0].Header() != "Mcp-Param-Region" {
		t.Fatalf("unexpected mirrored parameters %v", parameters)
	}

	result, err := tool.Call(ctx, map[string]any{"region": "us-west1"})
	if err != nil || result.Text() != "No alerts in us-west1." {
		t.Fatalf("unexpected result %v, %v", result, err)
	}
	transport.AssertCalledTool("regional-alerts", map[string]any{"region": "us-west1"}).
		AssertHeader("tools/call", "Mcp-Param-Region", "us-west1").
		AssertHeader("tools/call", "Mcp-Name", "regional-alerts").
		AssertHeader("tools/call", "Mcp-Method", "tools/call")

	if _, err := c.CallTool(ctx, "regional-alerts", map[string]any{"region": "Zürich"}); err != nil {
		t.Fatal(err)
	}
	transport.AssertHeader("tools/call", "Mcp-Param-Region", mcp.EncodeHeaderValue("Zürich"))
}

func TestAToolByNameAloneSendsOnlyTheStandardHeaders(t *testing.T) {
	c, transport := served(t)

	if _, err := c.CallTool(context.Background(), "current-weather", map[string]any{"location": "Oslo"}); err != nil {
		t.Fatal(err)
	}
	call := transport.Sent("tools/call")[0]
	for name := range call.Headers {
		if contains(name, "Param") {
			t.Fatalf("expected no mirrored headers, got %v", call.Headers)
		}
	}
}

func TestItSendsNoMirroredHeadersToALegacyServer(t *testing.T) {
	c, transport := served(t, client.WithProtocolVersion("2025-11-25"))
	ctx := context.Background()

	tool, err := c.Tool(ctx, "regional-alerts")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tool.Call(ctx, map[string]any{"region": "eu"}); err != nil {
		t.Fatal(err)
	}
	if headers := transport.Sent("tools/call")[0].Headers; len(headers) != 0 {
		t.Fatalf("expected no headers on the legacy protocol, got %v", headers)
	}
}

func TestAnArgumentOfTheWrongTypeForItsHeaderFails(t *testing.T) {
	c, transport := served(t)
	ctx := context.Background()

	tool, _ := c.Tool(ctx, "regional-alerts")
	_, err := tool.Call(ctx, map[string]any{"region": 42})
	if err == nil || !contains(err.Error(), "cannot be mirrored into the [Mcp-Param-Region] header") {
		t.Fatalf("expected a mirroring error, got %v", err)
	}
	transport.AssertNotCalledTool("regional-alerts")
}

func TestItExcludesAToolWhoseAnnotationIsInvalid(t *testing.T) {
	c := clienttestFake(t).
		ToolWith(map[string]any{"name": "broken", "inputSchema": map[string]any{
			"type":       "object",
			"properties": map[string]any{"list": map[string]any{"type": "array", "x-mcp-header": "List"}},
		}}, "never").
		Tool("fine", "ok").
		Client()

	tools, err := c.Tools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names(tools), []string{"fine"}) {
		t.Fatalf("expected only the valid tool, got %v", names(tools))
	}
}

func regionSchema(header string) map[string]any {
	region := map[string]any{"type": "string"}
	if header != "" {
		region["x-mcp-header"] = header
	}

	return map[string]any{"type": "object", "properties": map[string]any{"region": region}}
}

func TestAHeaderMismatchRelistsAndRetriesOnce(t *testing.T) {
	calls := 0
	listings := 0
	transport := scripted(t, func(method string, params map[string]any) any {
		switch method {
		case "server/discover":
			return modernDiscover(latest)
		case "tools/list":
			listings++
			header := ""
			if listings > 1 {
				header = "Region"
			}
			return map[string]any{"tools": []any{map[string]any{"name": "alerts", "inputSchema": regionSchema(header)}}}
		}
		calls++
		if calls == 1 {
			return &mcp.RPCError{Code: mcp.CodeHeaderMismatch, Message: "Header mismatch: the Mcp-Param-Region header is missing"}
		}
		return map[string]any{"content": []any{map[string]any{"type": "text", "text": "retried"}}}
	})
	c := transport.Client()
	ctx := context.Background()

	if _, err := c.Tools(ctx); err != nil {
		t.Fatal(err)
	}
	result, err := c.CallTool(ctx, "alerts", map[string]any{"region": "eu"})
	if err != nil || result.Text() != "retried" {
		t.Fatalf("expected the retried result, got %v, %v", result, err)
	}

	sent := transport.Sent("tools/call")
	if len(sent) != 2 || sent[0].Headers["Mcp-Param-Region"] != "" || sent[1].Headers["Mcp-Param-Region"] != "eu" {
		t.Fatalf("expected a retry with the header, got %+v", sent)
	}
	transport.AssertSentTimes("tools/list", 2)
}

func TestAHeaderMismatchIsNotRetriedWhenNothingNewIsMirrored(t *testing.T) {
	transport := scripted(t, func(method string, _ map[string]any) any {
		switch method {
		case "server/discover":
			return modernDiscover(latest)
		case "tools/list":
			return map[string]any{"tools": []any{map[string]any{"name": "alerts", "inputSchema": regionSchema("Region")}}}
		}
		return &mcp.RPCError{Code: mcp.CodeHeaderMismatch, Message: "Header mismatch"}
	})
	c := transport.Client()

	_, err := c.CallTool(context.Background(), "alerts", map[string]any{"region": "eu"})
	var rpcErr *mcp.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != mcp.CodeHeaderMismatch {
		t.Fatalf("expected the header mismatch, got %v", err)
	}
	// Unlisted, the call sent no headers, so it retried once with them.
	transport.AssertSentTimes("tools/call", 2)

	// Listed now, the same headers would be sent again: no retry.
	_, err = c.CallTool(context.Background(), "alerts", map[string]any{"region": "eu"})
	if !errors.As(err, &rpcErr) {
		t.Fatalf("expected the header mismatch, got %v", err)
	}
	transport.AssertSentTimes("tools/call", 3)
}

func TestOtherToolErrorsAreNotRetried(t *testing.T) {
	transport := scripted(t, func(method string, _ map[string]any) any {
		if method == "server/discover" {
			return modernDiscover(latest)
		}
		return &mcp.RPCError{Code: mcp.CodeInvalidParams, Message: "Unknown tool"}
	})

	if _, err := transport.Client().CallTool(context.Background(), "nope", nil); err == nil {
		t.Fatal("expected an error")
	}
	transport.AssertSentTimes("tools/call", 1).AssertNotSent("tools/list")
}

func TestToolFiltersHideAndRefuseTools(t *testing.T) {
	c, transport := served(t, client.OnlyTools("current-*", "regional-alerts", "env"), client.ExceptTools("env"))
	ctx := context.Background()

	tools, err := c.Tools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names(tools), []string{"current-weather", "regional-alerts"}) {
		t.Fatalf("unexpected tools %v", names(tools))
	}
	if c.AllowsTool("env") || c.AllowsTool("failing") || !c.AllowsTool("current-weather") {
		t.Fatal("unexpected filter results")
	}

	_, err = c.CallTool(ctx, "env", map[string]any{"name": "HOME"})
	if err == nil || err.Error() != "MCP tool [env] is not allowed on this client." {
		t.Fatalf("expected a refusal, got %v", err)
	}
	transport.AssertNotCalledTool("env")
}

func TestAnEmptyOnlyListOffersNoTools(t *testing.T) {
	c, _ := served(t, client.OnlyTools())

	tools, err := c.Tools(context.Background())
	if err != nil || len(tools) != 0 {
		t.Fatalf("expected no tools, got %v, %v", names(tools), err)
	}
}

func TestAnUnboundToolCannotBeCalled(t *testing.T) {
	tool, err := client.NewTool(nil, map[string]any{"name": "loose"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tool.Call(context.Background(), nil); err == nil || err.Error() != "Tool [loose] is not bound to a client." {
		t.Fatalf("expected an unbound error, got %v", err)
	}
	if tool.Definition()["name"] != "loose" {
		t.Fatalf("unexpected definition %v", tool.Definition())
	}
}

func TestItListsAndGetsPrompts(t *testing.T) {
	c, transport := served(t)
	ctx := context.Background()

	prompts, err := c.Prompts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(prompts) != 1 || prompts[0].Name != "describe-weather" || prompts[0].Arguments[0]["name"] != "tone" {
		t.Fatalf("unexpected prompts %+v", prompts)
	}

	result, err := c.GetPrompt(ctx, "describe-weather", map[string]any{"tone": "cheerful"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Text() != "Describe the weather in a cheerful tone." || result.String() != result.Text() {
		t.Fatalf("unexpected prompt %q", result.Text())
	}
	transport.AssertHeader("prompts/get", "Mcp-Name", "describe-weather")
}

func TestItListsAndReadsResources(t *testing.T) {
	c, transport := served(t)
	ctx := context.Background()

	resources, err := c.Resources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(resources) != 2 || resources[0].URI != "weather://guidelines" || resources[0].MimeType != "text/markdown" || resources[0].Size != -1 {
		t.Fatalf("unexpected resources %+v", resources)
	}

	read, err := c.ReadResource(ctx, "weather://guidelines")
	if err != nil {
		t.Fatal(err)
	}
	if read.Content() != "# Guidelines" || read.MimeType() != "text/markdown" || read.String() != "# Guidelines" {
		t.Fatalf("unexpected contents %+v", read)
	}
	transport.AssertHeader("resources/read", "Mcp-Name", "weather://guidelines")

	logo, err := c.ReadResource(ctx, "weather://logo")
	if err != nil {
		t.Fatal(err)
	}
	if string(logo.Bytes()) != "PNG-BYTES" || logo.MimeType() != "image/png" {
		t.Fatalf("expected the decoded blob, got %+v", logo)
	}

	templates, err := c.ResourceTemplates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(templates) != 1 || templates[0].URITemplate != "weather://cities/{city}" {
		t.Fatalf("unexpected templates %+v", templates)
	}
	city, err := c.ReadResource(ctx, "weather://cities/paris")
	if err != nil || city.Content() != "The climate of paris." {
		t.Fatalf("unexpected city %v, %v", city, err)
	}
}

func TestItRejectsMalformedResults(t *testing.T) {
	transport := scripted(t, func(method string, _ map[string]any) any {
		switch method {
		case "server/discover":
			return modernDiscover(latest)
		case "tools/call":
			return map[string]any{"content": "nope"}
		case "prompts/get":
			return map[string]any{"messages": []any{}, "description": 5}
		case "resources/read":
			return map[string]any{"contents": "nope"}
		case "prompts/list":
			return map[string]any{"prompts": []any{map[string]any{"name": ""}}}
		}
		return map[string]any{"resources": []any{map[string]any{"uri": "x://y", "name": "y", "size": 1.5}}}
	})
	c := transport.Client()
	ctx := context.Background()

	if _, err := c.CallTool(ctx, "x", nil); err == nil || err.Error() != "Invalid tools/call result from server." {
		t.Fatalf("unexpected %v", err)
	}
	if _, err := c.GetPrompt(ctx, "x", nil); err == nil || err.Error() != "Invalid prompts/get result from server." {
		t.Fatalf("unexpected %v", err)
	}
	if _, err := c.ReadResource(ctx, "x://y"); err == nil || err.Error() != "Invalid resources/read result from server." {
		t.Fatalf("unexpected %v", err)
	}
	if _, err := c.Prompts(ctx); err == nil || err.Error() != "Invalid prompt payload from server." {
		t.Fatalf("unexpected %v", err)
	}
	if _, err := c.Resources(ctx); err == nil || err.Error() != "Invalid resource payload from server." {
		t.Fatalf("unexpected %v", err)
	}
}

func TestServerInfoReadsIconsAndOptionalFields(t *testing.T) {
	c := scripted(t, func(string, map[string]any) any {
		discover := modernDiscover(latest)
		discover["_meta"] = map[string]any{"io.modelcontextprotocol/serverInfo": map[string]any{
			"name": "Iconic", "version": "1.0.0", "title": "Iconic Server", "websiteUrl": "https://iconic.example",
			"icons": []any{map[string]any{"src": "https://iconic.example/icon.png", "mimeType": "image/png", "sizes": []any{"48x48"}, "theme": "dark"}},
		}}
		return discover
	}).Client()

	info, err := c.ServerInfo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if info.Title != "Iconic Server" || info.WebsiteURL != "https://iconic.example" || len(info.Icons) != 1 ||
		info.Icons[0].Theme != "dark" || info.Icons[0].Sizes[0] != "48x48" {
		t.Fatalf("unexpected info %+v", info)
	}
}
