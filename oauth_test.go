package mcp_test

import (
	"errors"
	"net/http/httptest"
	"testing"

	"go.laravel.com/laraveltest"
	"go.laravel.com/web"

	mcp "github.com/reusserdesign/laravel-go-mcp"
)

func oauthApp(t *testing.T, server mcp.OAuthServer, env map[string]string) (*laraveltest.Client, *[]mcp.ClientRegistration) {
	t.Helper()

	var registered []mcp.ClientRegistration
	if server.Register == nil {
		server.Register = func(_ *web.Request, registration mcp.ClientRegistration) (mcp.RegisteredClient, error) {
			registered = append(registered, registration)
			if registration.Name == "explode" {
				return mcp.RegisteredClient{}, errors.New("the database is down")
			}
			return mcp.RegisteredClient{ID: "client-1", LogoURI: registration.LogoURI}, nil
		}
	}
	if server.AuthorizationEndpoint == "" {
		server.AuthorizationEndpoint, server.TokenEndpoint = "/oauth/authorize", "/oauth/token"
	}

	options := []laraveltest.Option{laraveltest.Env(map[string]string{"APP_URL": "https://app.example.test", "APP_DEBUG": "false"})}
	if env != nil {
		options = append(options, laraveltest.Env(env))
	}

	return appServingWith(t, options, mcp.Web("/mcp/private", weather(), web.MiddlewareFunc(func(r *web.Request, next web.Next) *web.Response {
		return web.Text("Unauthenticated.").WithStatus(401)
	})), mcp.OAuth(server)), &registered
}

func TestOAuthRoutesPublishAuthorizationServerMetadata(t *testing.T) {
	client, _ := oauthApp(t, mcp.OAuthServer{}, nil)

	for _, path := range []string{"/.well-known/oauth-authorization-server", "/.well-known/oauth-authorization-server/mcp/private"} {
		client.Get(path).
			AssertOK().
			AssertJSONPath("issuer", "https://app.example.test").
			AssertJSONPath("authorization_endpoint", "https://app.example.test/oauth/authorize").
			AssertJSONPath("token_endpoint", "https://app.example.test/oauth/token").
			AssertJSONPath("registration_endpoint", "https://app.example.test/oauth/register").
			AssertJSONPath("code_challenge_methods_supported", []string{"S256"}).
			AssertJSONPath("scopes_supported", []string{"mcp:use"}).
			AssertJSONPath("token_endpoint_auth_methods_supported", []string{"none", "client_secret_basic", "client_secret_post"})
	}

	client.Get("/.well-known/oauth-protected-resource/mcp/private").
		AssertOK().
		AssertJSONPath("authorization_servers", []string{"https://app.example.test"}).
		AssertJSONPath("scopes_supported", []string{"mcp:use"})

	post(t, client, "/mcp/private", "tools/list", "", nil).
		AssertUnauthorized().
		AssertHeader("WWW-Authenticate", `Bearer realm="mcp", resource_metadata="https://app.example.test/.well-known/oauth-protected-resource/mcp/private", scope="mcp:use"`)
}

func TestTheIssuerAndEndpointsMayBeElsewhere(t *testing.T) {
	client, _ := oauthApp(t, mcp.OAuthServer{
		AuthorizationEndpoint: "https://id.example.test/authorize",
		TokenEndpoint:         "https://id.example.test/token",
		RegistrationPath:      "clients",
		Scopes:                []string{"weather:read"},
	}, map[string]string{"MCP_AUTHORIZATION_SERVER": "https://id.example.test"})

	client.Get("/.well-known/oauth-authorization-server").
		AssertJSONPath("issuer", "https://id.example.test").
		AssertJSONPath("authorization_endpoint", "https://id.example.test/authorize").
		AssertJSONPath("registration_endpoint", "https://app.example.test/clients").
		AssertJSONPath("scopes_supported", []string{"weather:read"})
	client.PostJSON("/clients", map[string]any{"redirect_uris": []string{"https://claude.ai/api/mcp/auth_callback"}}).
		AssertStatus(201).
		AssertJSONPath("scope", "weather:read")
}

func TestClientsRegisterThemselves(t *testing.T) {
	client, registered := oauthApp(t, mcp.OAuthServer{}, nil)

	client.PostJSON("/oauth/register", map[string]any{
		"client_name":   "Claude",
		"redirect_uris": []string{"https://claude.ai/api/mcp/auth_callback"},
		"logo_uri":      "https://claude.ai/logo.png",
	}).
		AssertStatus(201).
		AssertJSONPath("client_id", "client-1").
		AssertJSONPath("grant_types", []string{"authorization_code", "refresh_token"}).
		AssertJSONPath("response_types", []string{"code"}).
		AssertJSONPath("redirect_uris", []string{"https://claude.ai/api/mcp/auth_callback"}).
		AssertJSONPath("scope", "mcp:use").
		AssertJSONPath("token_endpoint_auth_method", "none").
		AssertJSONPath("logo_uri", "https://claude.ai/logo.png")

	client.PostJSON("/oauth/register", map[string]any{"redirect_uris": []string{"http://localhost:6274/callback"}}).AssertStatus(201)
	equal(t, (*registered)[0].Name, "Claude")
	equal(t, (*registered)[1].Name, "localhost")
}

func TestRegistrationsAreChecked(t *testing.T) {
	client, _ := oauthApp(t, mcp.OAuthServer{CustomSchemes: []string{"cursor"}}, nil)

	for _, refused := range []struct {
		body        map[string]any
		code, error string
	}{
		{map[string]any{}, "invalid_client_metadata", "The redirect uris field is required."},
		{map[string]any{"redirect_uris": "https://a.test"}, "invalid_client_metadata", "The redirect uris field must be an array."},
		{map[string]any{"redirect_uris": make([]string, 11)}, "invalid_client_metadata", "The redirect uris field must have between 1 and 10 items."},
		{map[string]any{"redirect_uris": []string{"not a url"}}, "invalid_redirect_uri", "redirect_uris.0 is not a valid URL."},
		{map[string]any{"redirect_uris": []string{"https://user:pass@a.test/cb"}}, "invalid_redirect_uri", "redirect_uris.0 is not a valid URL."},
		{map[string]any{"redirect_uris": []string{"vscode://callback"}}, "invalid_redirect_uri", "redirect_uris.0 is not a valid URL."},
		{map[string]any{"redirect_uris": []string{"https://a.test/cb"}, "client_name": ""}, "invalid_client_metadata", "The client name field must be between 1 and 255 characters."},
		{map[string]any{"redirect_uris": []string{"https://a.test/cb"}, "logo_uri": "javascript:alert(1)"}, "invalid_client_metadata", "The logo uri field must be a valid URL."},
	} {
		client.PostJSON("/oauth/register", refused.body).
			AssertStatus(400).
			AssertJSONPath("error", refused.code).
			AssertJSONPath("error_description", refused.error)
	}

	client.PostJSON("/oauth/register", map[string]any{"redirect_uris": []string{"cursor://anysphere.cursor-mcp/oauth/callback"}}).AssertStatus(201)
	client.PostJSON("/oauth/register", map[string]any{"client_name": "explode", "redirect_uris": []string{"https://a.test/cb"}}).
		AssertStatus(500).
		AssertJSONPath("error", "server_error")
}

func TestRedirectDomainsLimitWhereClientsRedirect(t *testing.T) {
	client, _ := oauthApp(t, mcp.OAuthServer{}, map[string]string{"MCP_REDIRECT_DOMAINS": "https://claude.ai,http://localhost"})

	client.PostJSON("/oauth/register", map[string]any{"redirect_uris": []string{"https://claude.ai/api/mcp/auth_callback"}}).AssertStatus(201)
	client.PostJSON("/oauth/register", map[string]any{"redirect_uris": []string{"http://127.0.0.1:33418/callback"}}).AssertStatus(201)
	client.PostJSON("/oauth/register", map[string]any{"redirect_uris": []string{"https://claude.ai.evil.test/cb"}}).
		AssertStatus(400).
		AssertJSONPath("error_description", "redirect_uris.0 is not a permitted redirect domain.")
}

func TestWithoutRegisterThereIsNoRegistrationEndpoint(t *testing.T) {
	client := appServing(t, mcp.Web("/mcp/weather", weather()), mcp.OAuth(mcp.OAuthServer{AuthorizationEndpoint: "/a", TokenEndpoint: "/t"}))

	client.Get("/.well-known/oauth-authorization-server").AssertOK().AssertJSONMissing("registration_endpoint")
	client.PostJSON("/oauth/register", map[string]any{}).AssertNotFound()
}

func TestConsentPagesCantBeFramed(t *testing.T) {
	res := mcp.DenyFraming{}.Handle(web.NewRequest(httptest.NewRequest("GET", "/oauth/authorize", nil)), func(*web.Request) *web.Response {
		return web.Text("Approve?")
	})

	equal(t, res.Header.Get("X-Frame-Options"), "DENY")
	equal(t, res.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'")
}

func TestTheResourceMetadataURLMayBeResolved(t *testing.T) {
	client := appServing(t,
		mcp.Web("/mcp/private", weather(), web.MiddlewareFunc(func(*web.Request, web.Next) *web.Response {
			return web.Text("Unauthenticated.").WithStatus(401)
		})),
		mcp.Configure(func(cfg *mcp.Config) {
			cfg.ResourceMetadataURL = func(r *web.Request) string { return "https://id.example.test/meta" + r.URL.Path }
		}),
	)

	post(t, client, "/mcp/private", "tools/list", "", nil).
		AssertHeader("WWW-Authenticate", `Bearer realm="mcp", resource_metadata="https://id.example.test/meta/mcp/private"`)
}
