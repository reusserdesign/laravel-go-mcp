// Package client connects to Model Context Protocol servers, so an
// application can call their tools, read their resources, and get their
// prompts.
//
// A [Client] reaches a web server over Streamable HTTP, or starts a local
// server and talks to it over stdio:
//
//	github := client.Web("https://api.githubcopilot.com/mcp/", client.WithToken(token))
//	playwright := client.Local("npx", []string{"-y", "@playwright/mcp@latest", "--headless"})
//
//	tools, err := github.Tools(ctx)
//	result, err := github.CallTool(ctx, "search_issues", map[string]any{"query": "is:open"})
//	fmt.Println(result.Text())
//
// A client connects on first use. It asks for server/discover, which servers
// of the stateless protocol version 2026-07-28 answer, and falls back to
// initialize for servers of 2025-11-25 and 2025-06-18. [WithProtocolVersion]
// pins a version instead.
//
// A [Manager] builds named clients from [Config], and keeps them:
//
//	manager := client.NewManager(map[string]client.Config{
//		"linear": {URL: "https://mcp.linear.app/mcp", OAuth: &client.OAuthConfig{}},
//	})
//	linear, err := manager.Client("linear")
//
// A server that needs authorization answers with an
// [AuthorizationRequiredError]. [OAuthClient] gets tokens from its
// authorization server, and [OAuthRoutes] lets users authorize named clients
// in the browser.
//
// [WithCache] caches the discovery, listings, and resource reads that servers
// mark cacheable, in memory or in the application's cache store with
// [LaravelCache].
//
// Test code that uses clients with the clienttest package.
package client
