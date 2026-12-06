package mcp_test

import (
	"testing"

	mcp "github.com/reusserdesign/laravel-go-mcp"
)

func TestClientsAskForAPageSizeUpToTheMaximum(t *testing.T) {
	server := weather()
	server.MaxPageSize = 3
	client := testServer(t, server)

	page := client.Request("tools/list", map[string]any{"per_page": 2}).AssertOK().Result()
	equal(t, len(page["tools"].([]any)), 2)

	page = client.Request("tools/list", map[string]any{"per_page": 100}).AssertOK().Result()
	equal(t, len(page["tools"].([]any)), 3)

	client.Request("tools/list", map[string]any{"per_page": 0}).AssertErrorCode(mcp.CodeInvalidParams)
	client.Request("tools/list", map[string]any{"per_page": 1.5}).AssertErrorCode(mcp.CodeInvalidParams)
	client.Request("tools/list", map[string]any{"per_page": "2"}).AssertErrorCode(mcp.CodeInvalidParams)
	client.Request("tools/list", map[string]any{"cursor": 4}).AssertErrorCode(mcp.CodeInvalidParams)
}

func TestStatelessClientsCantInitializeOrPing(t *testing.T) {
	client := testServer(t, weather())

	client.Request("ping", nil).AssertErrorCode(mcp.CodeMethodNotFound)
	client.Request("initialize", map[string]any{"protocolVersion": "2025-11-25"}).AssertErrorCode(mcp.CodeMethodNotFound)
}

func TestServersWithoutCompletionsDontOfferThem(t *testing.T) {
	client := testServer(t, &mcp.Server{Name: "Plain", Tools: []mcp.Tool{CurrentWeatherTool{}}})

	capabilities := client.Request("server/discover", nil).Result()["capabilities"].(map[string]any)
	if _, ok := capabilities["completions"]; ok {
		t.Errorf("completions offered: %v", capabilities)
	}
	client.Request("completion/complete", map[string]any{
		"ref":      map[string]any{"type": "ref/prompt", "name": "x"},
		"argument": map[string]any{"name": "a", "value": ""},
	}).AssertErrorCode(mcp.CodeMethodNotFound)

	capabilities = testServer(t, weather()).Request("server/discover", nil).Result()["capabilities"].(map[string]any)
	equal(t, capabilities["completions"], map[string]any{})
}

func TestServersAddAndReplaceCapabilities(t *testing.T) {
	server := weather()
	server.Capabilities = map[string]any{"logging": map[string]any{}, "tools": map[string]any{"listChanged": true}}

	capabilities := testServer(t, server).Request("server/discover", nil).Result()["capabilities"].(map[string]any)
	equal(t, capabilities["logging"], map[string]any{})
	equal(t, capabilities["tools"], map[string]any{"listChanged": true})
}

type extensionsTool struct{}

func (extensionsTool) Description() string { return "Reports the client's UI support." }

func (extensionsTool) Handle(r *mcp.Request) (*mcp.Response, error) {
	if r.ClientSupportsExtension("io.modelcontextprotocol/ui") {
		return mcp.Text("ui"), nil
	}

	return mcp.Text("text"), nil
}

func TestToolsAskWhichExtensionsTheClientSupports(t *testing.T) {
	client := testServer(t, &mcp.Server{Name: "Extensions", Tools: []mcp.Tool{extensionsTool{}}})

	client.Tool(extensionsTool{}, nil).AssertSee("text")
	client.WithClientCapabilities(map[string]any{"extensions": map[string]any{"io.modelcontextprotocol/ui": map[string]any{}}}).
		Tool(extensionsTool{}, nil).AssertSee("ui")
}

func TestCompletionsMatchByPrefixIgnoringCase(t *testing.T) {
	equal(t, mcp.CompleteFrom("pa", "Paris", "Prague", "PALERMO"), []string{"Paris", "PALERMO"})
	equal(t, mcp.CompleteFrom("", "Paris", "Prague"), []string{"Paris", "Prague"})
	equal(t, mcp.CompleteFrom("x", "Paris"), []string{})
}
