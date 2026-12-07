// Command conformance-client is a laravel-go-mcp client for the official MCP
// conformance suite's client scenarios, mirroring the official Go SDK's
// everything-client. The suite runs it with the server URL as its argument
// and the scenario in MCP_CONFORMANCE_SCENARIO:
//
//	conformance client --command ./conformance-client --suite all
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/reusserdesign/laravel-go-mcp/client"
)

type scenario func(ctx context.Context, serverURL string, conformance map[string]any) error

var scenarios = map[string]scenario{
	"initialize":                          listTools,
	"tools_call":                          callAddNumbers,
	"request-metadata":                    connect,
	"elicitation-sep1034-client-defaults": callTool("test_client_elicitation_defaults"),
	"sse-retry":                           callTool("test_reconnection"),
	"json-schema-ref-no-deref":            listTools,
	"json-schema-2020-12-preservation":    echoSchema,
	"sep-2322-client-request-state":       callMRTRTools,
	"http-standard-headers":               useEveryVerb,
	"http-custom-headers":                 callContextTools,
	"http-invalid-tool-headers":           callEveryTool,
	"auth/client-credentials-basic":       authorizeWithClientCredentials,
}

// authScenarios run the authorization code flow.
var authScenarios = []string{
	"auth/2025-03-26-oauth-metadata-backcompat",
	"auth/2025-03-26-oauth-endpoint-fallback",
	"auth/authorization-server-migration",
	"auth/basic-cimd",
	"auth/iss-normalized",
	"auth/iss-not-advertised",
	"auth/iss-supported",
	"auth/iss-supported-missing",
	"auth/iss-unexpected",
	"auth/iss-wrong-issuer",
	"auth/metadata-default",
	"auth/metadata-issuer-mismatch",
	"auth/metadata-var1",
	"auth/metadata-var2",
	"auth/metadata-var3",
	"auth/offline-access-not-supported",
	"auth/offline-access-scope",
	"auth/pre-registration",
	"auth/resource-mismatch",
	"auth/scope-from-scopes-supported",
	"auth/scope-from-www-authenticate",
	"auth/scope-omitted-when-undefined",
	"auth/scope-retry-limit",
	"auth/scope-step-up",
	"auth/token-endpoint-auth-basic",
	"auth/token-endpoint-auth-none",
	"auth/token-endpoint-auth-post",
}

func main() {
	for _, name := range authScenarios {
		scenarios[name] = authorizeWithCode
	}
	if len(os.Args) != 2 {
		usage("Usage: %s <server-url>", os.Args[0])
	}
	name := os.Getenv("MCP_CONFORMANCE_SCENARIO")
	run, ok := scenarios[name]
	if !ok {
		usage("Unknown scenario: %q", name)
	}

	var conformance map[string]any
	if raw := os.Getenv("MCP_CONFORMANCE_CONTEXT"); raw != "" {
		_ = json.Unmarshal([]byte(raw), &conformance)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	if err := run(ctx, os.Args[1], conformance); err != nil {
		log.Fatalf("Scenario %q failed: %v", name, err)
	}
}

func usage(format string, args ...any) {
	names := make([]string, 0, len(scenarios))
	for name := range scenarios {
		names = append(names, name)
	}
	sort.Strings(names)
	log.Fatalf("%s\nAvailable scenarios:\n  - %s", fmt.Sprintf(format, args...), strings.Join(names, "\n  - "))
}

func newClient(serverURL string, options ...client.Option) *client.Client {
	return client.Web(serverURL, append([]client.Option{client.WithClientInfo("test-client", "1.0.0")}, options...)...)
}

func connect(ctx context.Context, serverURL string, _ map[string]any) error {
	c := newClient(serverURL)
	defer c.Close()

	return c.Connect(ctx)
}

func listTools(ctx context.Context, serverURL string, _ map[string]any) error {
	c := newClient(serverURL)
	defer c.Close()

	_, err := c.Tools(ctx)

	return err
}

func callAddNumbers(ctx context.Context, serverURL string, _ map[string]any) error {
	c := newClient(serverURL)
	defer c.Close()

	if _, err := c.Tool(ctx, "add_numbers"); err != nil {
		return err
	}
	_, err := c.CallTool(ctx, "add_numbers", map[string]any{"a": 5, "b": 3})

	return err
}

// callTool lists the tools and calls name, which needs a feature the client
// may lack, such as elicitation; the suite judges what the client sent.
func callTool(name string) scenario {
	return func(ctx context.Context, serverURL string, _ map[string]any) error {
		c := newClient(serverURL)
		defer c.Close()

		if _, err := c.Tool(ctx, name); err != nil {
			return err
		}
		_, err := c.CallTool(ctx, name, map[string]any{})

		return err
	}
}

func echoSchema(ctx context.Context, serverURL string, _ map[string]any) error {
	c := newClient(serverURL)
	defer c.Close()

	tool, err := c.Tool(ctx, "json_schema_2020_12_tool")
	if err != nil {
		return err
	}
	_, err = c.CallTool(ctx, "json_schema_echo", map[string]any{"schema": tool.InputSchema})

	return err
}

func callMRTRTools(ctx context.Context, serverURL string, _ map[string]any) error {
	c := newClient(serverURL)
	defer c.Close()

	for _, name := range []string{"test_mrtr_echo_state", "test_mrtr_no_state", "test_mrtr_unrelated", "test_mrtr_no_result_type"} {
		if _, err := c.CallTool(ctx, name, map[string]any{}); err != nil {
			log.Printf("CallTool(%q): %v", name, err)
		}
	}

	return nil
}

func useEveryVerb(ctx context.Context, serverURL string, _ map[string]any) error {
	c := newClient(serverURL)
	defer c.Close()

	if tools, err := c.Tools(ctx); err == nil && len(tools) > 0 {
		_, _ = c.CallTool(ctx, tools[0].Name, map[string]any{})
	}
	if resources, err := c.Resources(ctx); err == nil && len(resources) > 0 {
		_, _ = c.ReadResource(ctx, resources[0].URI)
	}
	if prompts, err := c.Prompts(ctx); err == nil && len(prompts) > 0 {
		_, _ = c.GetPrompt(ctx, prompts[0].Name, map[string]any{})
	}

	return nil
}

func callContextTools(ctx context.Context, serverURL string, conformance map[string]any) error {
	c := newClient(serverURL)
	defer c.Close()

	if _, err := c.Tools(ctx); err != nil {
		return err
	}
	calls, _ := conformance["toolCalls"].([]any)
	for _, item := range calls {
		call, _ := item.(map[string]any)
		name, _ := call["name"].(string)
		arguments, _ := call["arguments"].(map[string]any)
		if arguments == nil {
			arguments = map[string]any{}
		}
		if _, err := c.CallTool(ctx, name, arguments); err != nil {
			log.Printf("CallTool(%q): %v", name, err)
		}
	}

	return nil
}

func callEveryTool(ctx context.Context, serverURL string, _ map[string]any) error {
	c := newClient(serverURL)
	defer c.Close()

	tools, err := c.Tools(ctx)
	if err != nil {
		return err
	}
	for _, tool := range tools {
		if _, err := tool.Call(ctx, map[string]any{"region": "us-west1"}); err != nil {
			log.Printf("call %q rejected: %v", tool.Name, err)
		}
	}

	return nil
}

const (
	redirectURI       = "http://localhost:3000/callback"
	clientMetadataURL = "https://conformance-test.local/client-metadata.json"
)

// authorizeWithCode lists the tools and calls test-tool, authorizing with
// the authorization code flow and PKCE whenever the server asks, at most
// three times.
func authorizeWithCode(ctx context.Context, serverURL string, conformance map[string]any) error {
	config := client.OAuthConfig{RedirectURI: redirectURI}
	config.ClientID, _ = conformance["client_id"].(string)
	config.ClientSecret, _ = conformance["client_secret"].(string)
	c := newClient(serverURL, client.WithOAuth(config))
	defer c.Close()

	return withAuthorization(ctx, c, func(o *client.OAuthClient) (*client.TokenSet, error) {
		authorization, err := o.Authorize(ctx, "")
		if err != nil {
			return nil, err
		}
		query, err := followAuthorization(ctx, authorization.URL)
		if err != nil {
			return nil, err
		}

		return o.Exchange(ctx, authorization.Pending, query)
	})
}

func authorizeWithClientCredentials(ctx context.Context, serverURL string, conformance map[string]any) error {
	config := client.OAuthConfig{}
	config.ClientID, _ = conformance["client_id"].(string)
	config.ClientSecret, _ = conformance["client_secret"].(string)
	c := newClient(serverURL, client.WithOAuth(config))
	defer c.Close()

	return withAuthorization(ctx, c, func(o *client.OAuthClient) (*client.TokenSet, error) {
		return o.ClientCredentials(ctx)
	})
}

func withAuthorization(ctx context.Context, c *client.Client, authorize func(o *client.OAuthClient) (*client.TokenSet, error)) error {
	use := func() error {
		if _, err := c.Tools(ctx); err != nil {
			return err
		}
		_, err := c.CallTool(ctx, "test-tool", map[string]any{})

		return err
	}

	for range 3 {
		err := use()
		var required *client.AuthorizationRequiredError
		if !errors.As(err, &required) {
			return err
		}

		options := []client.OAuthOption{client.WithClientIDMetadataURL(clientMetadataURL)}
		if metadata := required.ResourceMetadataURL(); metadata != "" {
			options = append(options, client.WithResourceMetadataURL(metadata))
		}
		if scope := required.Scope(); scope != "" {
			options = append(options, client.WithChallengeScope(scope))
		}
		o, err := c.OAuth(options...)
		if err != nil {
			return err
		}
		token, err := authorize(o)
		if err != nil {
			return err
		}
		c.Transport().(*client.HTTPTransport).SetToken(token.AccessToken)
	}

	return errors.New("the server still asks for authorization after three attempts")
}

// followAuthorization visits the authorization URL, which the suite's
// authorization server answers by redirecting straight back with the code,
// and returns the callback's query.
func followAuthorization(ctx context.Context, authorizationURL string) (url.Values, error) {
	browser := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, authorizationURL, nil)
	if err != nil {
		return nil, err
	}
	res, err := browser.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()

	location, err := url.Parse(res.Header.Get("Location"))
	if err != nil || !slices.Contains([]int{http.StatusFound, http.StatusSeeOther, http.StatusMovedPermanently, http.StatusTemporaryRedirect}, res.StatusCode) {
		return nil, fmt.Errorf("the authorization server answered %d without a redirect", res.StatusCode)
	}

	return location.Query(), nil
}
