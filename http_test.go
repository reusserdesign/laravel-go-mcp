package mcp_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/laraveltest"
	"go.laravel.com/web"

	mcp "github.com/reusserdesign/laravel-go-mcp"
)

func TestToolsAreCalledOverHTTP(t *testing.T) {
	client := newApp(t)

	res := post(t, client, "/mcp/weather", "tools/call", "current-weather", map[string]any{
		"name": "current-weather", "arguments": map[string]any{"location": "Paris"},
	})

	res.AssertOK().
		AssertHeader("Content-Type", "application/json").
		AssertJSONPath("id", 1).
		AssertJSONPath("result.resultType", "complete").
		AssertJSONPath("result.isError", false).
		AssertJSONPath("result.content.0.text", "The weather in Paris is 72°F and sunny.")
}

func TestStringsReachToolsUntrimmed(t *testing.T) {
	client := newApp(t)

	post(t, client, "/mcp/weather", "tools/call", "current-weather", map[string]any{
		"name": "current-weather", "arguments": map[string]any{"location": "  Paris  "},
	}).AssertJSONPath("result.content.0.text", "The weather in   Paris   is 72°F and sunny.")
}

func TestStatelessRequestsMustMirrorTheirHeaders(t *testing.T) {
	client := newApp(t)
	call := rpc("tools/call", map[string]any{"name": "current-weather", "arguments": map[string]any{"location": "Paris"}})

	client.PostBody("/mcp/weather", "application/json", body(t, rpc("tools/list", nil))).
		AssertBadRequest().
		AssertJSONPath("error.code", -32020)

	client.
		WithHeader("Mcp-Protocol-Version", version).
		WithHeader("Mcp-Method", "tools/call").
		WithHeader("Mcp-Name", "get-forecast").
		PostBody("/mcp/weather", "application/json", body(t, call)).
		AssertBadRequest().
		AssertJSONPathWhere("error.message", func(message string) bool { return strings.Contains(message, "Mcp-Name") })

	client.
		WithHeader("Mcp-Protocol-Version", version).
		WithHeader("Mcp-Method", "tools/call").
		WithHeader("Mcp-Name", "=?base64?Y3VycmVudC13ZWF0aGVy?=").
		PostBody("/mcp/weather", "application/json", body(t, call)).
		AssertOK()

	client.
		WithHeader("Mcp-Protocol-Version", version).
		WithHeader("Mcp-Method", "tools/call").
		WithHeader("Mcp-Name", "=?base64?not base64?=").
		PostBody("/mcp/weather", "application/json", body(t, call)).
		AssertBadRequest().
		AssertJSONPath("error.message", "Header mismatch: the Mcp-Name header is malformed")
}

func TestStatelessRequestsMissingTheirVersionAreInvalidWhateverTheirHeaders(t *testing.T) {
	client := newApp(t)
	request := map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": map[string]any{
		"_meta": map[string]any{"io.modelcontextprotocol/clientCapabilities": map[string]any{}},
	}}

	client.
		WithHeader("Mcp-Protocol-Version", version).
		WithHeader("Mcp-Method", "tools/list").
		PostBody("/mcp/weather", "application/json", body(t, request)).
		AssertBadRequest().
		AssertJSONPath("error.code", -32602).
		AssertJSONPath("error.message", "Invalid params: the request [_meta] is missing the required [io.modelcontextprotocol/protocolVersion] member.")
}

func TestMirroredArgumentsMustMatchTheirHeaders(t *testing.T) {
	client := newApp(t)
	params := map[string]any{"name": "regional-alerts", "arguments": map[string]any{"region": "us-west1"}}

	post(t, client, "/mcp/weather", "tools/call", "regional-alerts", params).
		AssertBadRequest().
		AssertJSONPath("error.code", -32020)

	client.
		WithHeader("Mcp-Protocol-Version", version).
		WithHeader("Mcp-Method", "tools/call").
		WithHeader("Mcp-Name", "regional-alerts").
		WithHeader("Mcp-Param-Region", "us-east1").
		PostBody("/mcp/weather", "application/json", body(t, rpc("tools/call", params))).
		AssertBadRequest().
		AssertJSONPath("error.message", "Header mismatch: Mcp-Param-Region header does not match the [region] argument")

	client.
		WithHeader("Mcp-Protocol-Version", version).
		WithHeader("Mcp-Method", "tools/call").
		WithHeader("Mcp-Name", "regional-alerts").
		WithHeader("Mcp-Param-Region", "us-west1").
		PostBody("/mcp/weather", "application/json", body(t, rpc("tools/call", params))).
		AssertOK().
		AssertJSONPath("result.content.0.text", "No alerts in us-west1.")
}

func TestUnsupportedVersionsNameTheSupportedOnes(t *testing.T) {
	client := newApp(t)
	request := rpc("tools/list", nil)
	request["params"].(map[string]any)["_meta"].(map[string]any)["io.modelcontextprotocol/protocolVersion"] = "1900-01-01"

	client.
		WithHeader("Mcp-Protocol-Version", "1900-01-01").
		WithHeader("Mcp-Method", "tools/list").
		PostBody("/mcp/weather", "application/json", body(t, request)).
		AssertBadRequest().
		AssertJSONPath("error", map[string]any{
			"code":    -32022,
			"message": "Unsupported protocol version",
			"data":    map[string]any{"supported": []string{"2026-07-28"}, "requested": "1900-01-01"},
		})
}

func TestLegacyClientsInitialize(t *testing.T) {
	client := newApp(t)

	client.PostBody("/mcp/weather", "application/json", body(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      "init",
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": "2025-06-18",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "legacy", "version": "1.0.0"},
		},
	})).
		AssertOK().
		AssertHeaderMissing("Mcp-Session-Id").
		AssertJSONPath("id", "init").
		AssertJSONPath("result.protocolVersion", "2025-06-18").
		AssertJSONPath("result.serverInfo.name", "Weather Server").
		AssertJSONPath("result.serverInfo.version", "1.0.0").
		AssertJSONPath("result.capabilities.tools", map[string]any{"listChanged": false})

	client.PostBody("/mcp/weather", "application/json", body(t, map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})).
		AssertAccepted()

	client.WithHeader("Mcp-Protocol-Version", "2025-06-18").
		PostBody("/mcp/weather", "application/json", body(t, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"})).
		AssertOK().
		AssertJSONPathWhere("result.tools", func(tools []any) bool { return len(tools) > 3 })

	client.WithHeader("Mcp-Protocol-Version", "2024-01-01").
		PostBody("/mcp/weather", "application/json", body(t, map[string]any{"jsonrpc": "2.0", "id": 3, "method": "tools/list"})).
		AssertBadRequest().
		AssertJSONPath("error.code", -32022)

	client.PostBody("/mcp/weather", "application/json", body(t, map[string]any{"jsonrpc": "2.0", "id": 4, "method": "ping"})).
		AssertJSONPath("result.resultType", "complete")
}

func TestErrorsMapToHTTPStatuses(t *testing.T) {
	client := newApp(t)

	post(t, client, "/mcp/weather", "nope/nope", "", nil).
		AssertNotFound().
		AssertJSONPath("error.code", -32601)

	client.PostBody("/mcp/weather", "application/json", []byte("{not json")).
		AssertBadRequest().
		AssertJSONPath("error.code", -32700).
		AssertJSONMissingPath("id")

	client.PostBody("/mcp/weather", "application/json", []byte(`[{"jsonrpc":"2.0","id":1,"method":"ping"}]`)).
		AssertBadRequest().
		AssertJSONPath("error.code", -32600)

	client.PostBody("/mcp/weather", "application/json", []byte(`{"jsonrpc":"1.0","id":7,"method":"ping"}`)).
		AssertBadRequest().
		AssertJSONPath("id", 7).
		AssertJSONPath("error.code", -32600)

	client.Get("/mcp/weather").AssertMethodNotAllowed()
}

func TestForeignOriginsAreRefused(t *testing.T) {
	client := newApp(t)
	ping := body(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"})

	client.WithHeader("Origin", "https://evil.example.com").
		PostBody("/mcp/weather", "application/json", ping).
		AssertForbidden()

	client.WithHeader("Origin", "https://app.example.test").
		PostBody("/mcp/weather", "application/json", ping).
		AssertOK()
}

func TestRebindingOriginsAreRefusedEvenWhenTheyMatchTheHost(t *testing.T) {
	client := newApp(t)
	ping := body(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"})

	// A page on evil.example.com, whose name now resolves to this server,
	// sends its own host and origin.
	rebound := httptest.NewRequest(http.MethodPost, "http://evil.example.com/mcp/weather", bytes.NewReader(ping))
	rebound.Header.Set("Content-Type", "application/json")
	rebound.Header.Set("Origin", "http://evil.example.com")

	client.Do(rebound).AssertForbidden()
}

func TestAllowedOriginsAreConfigurable(t *testing.T) {
	client := newApp(t, laraveltest.Env(map[string]string{"MCP_ALLOWED_ORIGINS": "https://inspector.example.com"}))

	client.WithHeader("Origin", "https://inspector.example.com").
		PostBody("/mcp/weather", "application/json", body(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"})).
		AssertOK()
}

func TestProgressTurnsTheResponseIntoAnEventStream(t *testing.T) {
	client := newApp(t)

	res := post(t, client, "/mcp/weather", "tools/call", "import-cities", map[string]any{"name": "import-cities", "arguments": map[string]any{}}).
		AssertOK().
		AssertHeaderContains("Content-Type", "text/event-stream")

	messages := events(t, res)
	if len(messages) != 3 {
		t.Fatalf("got %d messages, want 3: %v", len(messages), messages)
	}
	checks := map[string]any{
		"0.method":                "notifications/progress",
		"0.params.progressToken":  "progress-1",
		"1.params.message":        "Importing Tokyo...",
		"2.id":                    float64(1),
		"2.result.content.0.text": "All cities imported.",
	}
	for at, want := range checks {
		if got := path(asAny(messages), at); !reflect.DeepEqual(got, want) {
			t.Errorf("%s is %v, want %v", at, got, want)
		}
	}
	if strings.Contains(res.Body, "</stream>") {
		t.Errorf("the stream sent an end event:\n%s", res.Body)
	}
}

func asAny(messages []map[string]any) []any {
	all := make([]any, len(messages))
	for i, m := range messages {
		all[i] = m
	}

	return all
}

func TestAuthenticatedServersAskForABearerToken(t *testing.T) {
	client := newApp(t)

	post(t, client, "/mcp/private", "tools/list", "", nil).
		AssertUnauthorized().
		AssertHeader("WWW-Authenticate", `Bearer realm="mcp"`)

	post(t, client.WithToken(token), "/mcp/private", "tools/call", "who-am-i", map[string]any{"name": "who-am-i", "arguments": map[string]any{}}).
		AssertOK().
		AssertJSONPath("result.content.0.text", "You are Taylor.")

	post(t, client.WithToken(token), "/mcp/private", "tools/list", "", nil).
		AssertOK().
		AssertJSONPathWhere("result.tools", func(tools []map[string]any) bool {
			for _, tool := range tools {
				if tool["name"] == "subscriber" {
					return true
				}
			}
			return false
		})
}

func TestGuestsGetA401WhateverTheyAccept(t *testing.T) {
	client := newApp(t)

	client.
		WithHeader("Accept", "text/event-stream, application/json").
		WithHeader("Mcp-Protocol-Version", version).
		WithHeader("Mcp-Method", "tools/list").
		PostBody("/mcp/private", "application/json", body(t, rpc("tools/list", nil))).
		AssertUnauthorized()
}

func TestAnAuthorizationServerPublishesProtectedResourceMetadata(t *testing.T) {
	client := newApp(t, laraveltest.Env(map[string]string{
		"MCP_AUTHORIZATION_SERVERS": "https://id.example.test",
		"MCP_SCOPES":                "mcp:read,mcp:write",
	}))

	post(t, client, "/mcp/private", "tools/list", "", nil).
		AssertUnauthorized().
		AssertHeader("WWW-Authenticate", `Bearer realm="mcp", resource_metadata="https://app.example.test/.well-known/oauth-protected-resource/mcp/private", scope="mcp:read mcp:write"`)

	client.Get("/.well-known/oauth-protected-resource/mcp/private").
		AssertOK().
		AssertJSONPath("resource", "https://app.example.test/mcp/private").
		AssertJSONPath("authorization_servers", []string{"https://id.example.test"}).
		AssertJSONPath("bearer_methods_supported", []string{"header"}).
		AssertJSONPath("scopes_supported", []string{"mcp:read", "mcp:write"})

	client.Get("/.well-known/oauth-protected-resource").
		AssertOK().
		AssertJSONPath("resource", "https://app.example.test")
}

func TestWithoutAnAuthorizationServerThereIsNoMetadata(t *testing.T) {
	newApp(t).Get("/.well-known/oauth-protected-resource/mcp/private").AssertNotFound()
}

func TestSubscriptionsAreAcknowledgedAndClosed(t *testing.T) {
	client := newApp(t)

	res := post(t, client, "/mcp/weather", "subscriptions/listen", "", map[string]any{
		"notifications": map[string]any{"toolsListChanged": true},
	})

	res.AssertOK().
		AssertSee("notifications/subscriptions/acknowledged").
		AssertSee(`"io.modelcontextprotocol/subscriptionId":1`)
}

func TestTheAuthorizeHookSeesTheHTTPRequest(t *testing.T) {
	server := weather()
	server.AuthorizeTool = func(r *mcp.Request, tool mcp.ToolInfo) error {
		if tool.ReadOnly || r.HTTP().Header.Get("X-Scopes") == "mcp:write" {
			return nil
		}

		return web.Errorf(http.StatusForbidden, "The `%s` tool requires the `mcp:write` scope.", tool.Name)
	}
	client := laraveltest.New(t, laravel.Options{
		Packages: []laravel.Package{mcp.New(mcp.Web("/mcp", server, auth.Via(apiTokens)))},
	}, laraveltest.Env(map[string]string{"APP_URL": "https://app.example.test", "APP_DEBUG": "false"})).WithToken(token)

	post(t, client, "/mcp", "tools/call", "import-cities", map[string]any{"name": "import-cities", "arguments": map[string]any{}}).
		AssertOK().
		AssertJSONPath("result.isError", true).
		AssertJSONPath("result.content.0.text", "The `import-cities` tool requires the `mcp:write` scope.")

	post(t, client.WithHeader("X-Scopes", "mcp:write"), "/mcp", "tools/call", "who-am-i", map[string]any{"name": "who-am-i", "arguments": map[string]any{}}).
		AssertOK().
		AssertJSONPath("result.content.0.text", "You are Taylor.")
}
