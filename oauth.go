package mcp

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"go.laravel.com/config"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

// OAuthScope is the scope laravel/mcp's OAuth routes advertise and grant.
const OAuthScope = "mcp:use"

// OAuthServer makes the application the OAuth authorization server for its
// MCP endpoints, as laravel/mcp's Mcp::oauthRoutes() does: it publishes
// authorization server metadata (RFC 8414) at
// /.well-known/oauth-authorization-server, protected resource metadata
// naming it, and, when Register is set, a dynamic client registration
// endpoint (RFC 7591) that MCP clients such as Claude register themselves
// with.
//
// The authorization and token endpoints are the application's own, such as
// those of laravel-go-passport, which may serve all of this itself; use
// OAuthServer with another OAuth implementation.
//
//	mcp.New(
//		mcp.Web("/mcp/weather", mcpservers.Weather(), auth.Via(tokens.User)),
//		mcp.OAuth(mcp.OAuthServer{
//			AuthorizationEndpoint: "/oauth/authorize",
//			TokenEndpoint:         "/oauth/token",
//			Register:              clients.RegisterPublic,
//		}),
//	)
type OAuthServer struct {
	// Issuer defaults to APP_URL, or MCP_AUTHORIZATION_SERVER when set.
	Issuer string
	// AuthorizationEndpoint and TokenEndpoint are URLs, or paths under
	// APP_URL.
	AuthorizationEndpoint string
	TokenEndpoint         string
	// RegistrationPath is where clients register. It defaults to
	// /oauth/register.
	RegistrationPath string
	// Register creates a public client using the authorization code grant
	// with PKCE for a registration the endpoint has checked. Leave it nil
	// to publish no registration endpoint.
	Register func(r *web.Request, registration ClientRegistration) (RegisteredClient, error)
	// Scopes are the scopes the metadata advertises. They default to
	// mcp:use.
	Scopes []string
	// RedirectDomains are the URL prefixes, such as https://claude.ai, that
	// registered http and https redirect URIs must start with. * allows any
	// and is the default; listing localhost allows any port on it. It
	// defaults to MCP_REDIRECT_DOMAINS when that's set.
	RedirectDomains []string
	// CustomSchemes are the schemes of native clients' redirect URIs, such
	// as cursor or vscode. They default to MCP_CUSTOM_SCHEMES.
	CustomSchemes []string
}

// ClientRegistration is a client's dynamic registration request, checked.
type ClientRegistration struct {
	// Name is client_name, name, or the first redirect URI's host.
	Name         string
	RedirectURIs []string
	LogoURI      string
	ClientURI    string
}

// RegisteredClient is the client a registration created.
type RegisteredClient struct {
	ID string
	// GrantTypes default to authorization_code and refresh_token.
	GrantTypes   []string
	RedirectURIs []string
	// LogoURI and ClientURI are returned when the client stored them.
	LogoURI   string
	ClientURI string
}

// OAuth publishes the application's OAuth authorization server metadata and
// client registration endpoint for its MCP servers. See [OAuthServer].
func OAuth(server OAuthServer) Option {
	return func(s *Servers) {
		s.oauth = &server
	}
}

// DenyFraming is middleware for an authorization server's consent pages:
// it keeps other sites from framing them, so a page can't trick a user into
// approving a client by overlaying it.
type DenyFraming struct{}

func (DenyFraming) Handle(r *web.Request, next web.Next) *web.Response {
	res := next(r)
	res.Header.Set("X-Frame-Options", "DENY")
	res.Header.Add("Content-Security-Policy", "frame-ancestors 'none'")

	return res
}

func (o *OAuthServer) defaults(cfg *Config, env func(string) []string) {
	if o.Issuer == "" {
		if servers := env("MCP_AUTHORIZATION_SERVER"); len(servers) > 0 {
			o.Issuer = servers[0]
		}
	}
	if len(o.Scopes) == 0 {
		o.Scopes = []string{OAuthScope}
	}
	if o.RedirectDomains == nil {
		o.RedirectDomains = env("MCP_REDIRECT_DOMAINS")
		if len(o.RedirectDomains) == 0 {
			o.RedirectDomains = []string{"*"}
		}
	}
	if o.CustomSchemes == nil {
		o.CustomSchemes = env("MCP_CUSTOM_SCHEMES")
	}
	o.RegistrationPath = "/" + strings.TrimLeft(cmp.Or(o.RegistrationPath, "/oauth/register"), "/")
	if len(cfg.Scopes) == 0 {
		cfg.Scopes = o.Scopes
	}
}

// issuer is the authorization server's issuer identifier.
func (o *OAuthServer) issuer(ctx context.Context) string {
	if o.Issuer != "" {
		return o.Issuer
	}

	return strings.TrimRight(config.From(ctx).App.URL, "/")
}

func absolute(ctx context.Context, endpoint string) string {
	if strings.Contains(endpoint, "://") {
		return endpoint
	}

	return appURL(ctx, endpoint)
}

func (o *OAuthServer) routes(route *routing.Router, paths []string) {
	metadata := func(r *web.Request) *web.Response {
		document := map[string]any{
			"issuer":                                o.issuer(r),
			"authorization_endpoint":                absolute(r, o.AuthorizationEndpoint),
			"token_endpoint":                        absolute(r, o.TokenEndpoint),
			"response_types_supported":              []string{"code"},
			"code_challenge_methods_supported":      []string{"S256"},
			"scopes_supported":                      o.Scopes,
			"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
			"token_endpoint_auth_methods_supported": []string{"none", "client_secret_basic", "client_secret_post"},
		}
		if o.Register != nil {
			document["registration_endpoint"] = appURL(r, o.RegistrationPath)
		}

		return rpcResponse(http.StatusOK, document)
	}

	route.Get(authorizationServerPath, metadata).Name("mcp.oauth.authorization-server")
	for _, path := range paths {
		route.Get(authorizationServerPath+path, metadata)
	}
	if o.Register != nil {
		route.Post(o.RegistrationPath, o.register).Name("mcp.oauth.register")
	}
}

const authorizationServerPath = "/.well-known/oauth-authorization-server"

// registrationError is an RFC 7591 error response.
func registrationError(status int, code, description string) *web.Response {
	return rpcResponse(status, map[string]any{"error": code, "error_description": description})
}

// register answers a dynamic client registration.
func (o *OAuthServer) register(r *web.Request) *web.Response {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil {
		return registrationError(http.StatusBadRequest, "invalid_client_metadata", "The request body could not be read.")
	}
	var request map[string]any
	if err := json.Unmarshal(raw, &request); err != nil {
		return registrationError(http.StatusBadRequest, "invalid_client_metadata", "The request body must be a JSON object.")
	}

	registration, code, problem := o.check(request)
	if problem != "" {
		return registrationError(http.StatusBadRequest, code, problem)
	}

	client, err := o.Register(r, registration)
	if err != nil {
		r.Report(err)

		return registrationError(http.StatusInternalServerError, "server_error", "The client could not be registered.")
	}

	response := map[string]any{
		"client_id":                  client.ID,
		"grant_types":                orSlice(client.GrantTypes, []string{"authorization_code", "refresh_token"}),
		"response_types":             []string{"code"},
		"redirect_uris":              orSlice(client.RedirectURIs, registration.RedirectURIs),
		"scope":                      strings.Join(o.Scopes, " "),
		"token_endpoint_auth_method": "none",
	}
	if client.LogoURI != "" {
		response["logo_uri"] = client.LogoURI
	}
	if client.ClientURI != "" {
		response["client_uri"] = client.ClientURI
	}

	return rpcResponse(http.StatusCreated, response)
}

// check validates a registration request as laravel/mcp's
// OAuthRegisterController does, returning the error code and description
// of the first problem.
func (o *OAuthServer) check(request map[string]any) (ClientRegistration, string, string) {
	const invalidMetadata = "invalid_client_metadata"
	var registration ClientRegistration

	for _, field := range []string{"client_name", "name"} {
		value, present := request[field]
		if !present || value == nil {
			continue
		}
		text, ok := value.(string)
		label := strings.ReplaceAll(field, "_", " ")
		switch {
		case !ok:
			return registration, invalidMetadata, fmt.Sprintf("The %s field must be a string.", label)
		case text == "" || utf8.RuneCountInString(text) > 255:
			return registration, invalidMetadata, fmt.Sprintf("The %s field must be between 1 and 255 characters.", label)
		}
		if registration.Name == "" {
			registration.Name = text
		}
	}

	uris, ok := request["redirect_uris"].([]any)
	switch {
	case request["redirect_uris"] == nil:
		return registration, invalidMetadata, "The redirect uris field is required."
	case !ok:
		return registration, invalidMetadata, "The redirect uris field must be an array."
	case len(uris) < 1 || len(uris) > 10:
		return registration, invalidMetadata, "The redirect uris field must have between 1 and 10 items."
	}
	for i, value := range uris {
		attribute := fmt.Sprintf("redirect_uris.%d", i)
		uri, ok := value.(string)
		if !ok || uri == "" || len(uri) > 1024 {
			return registration, "invalid_redirect_uri", attribute + " is not a valid URL."
		}
		if problem := o.checkRedirectURI(uri); problem != "" {
			return registration, "invalid_redirect_uri", attribute + problem
		}
		registration.RedirectURIs = append(registration.RedirectURIs, uri)
	}

	for field, target := range map[string]*string{"logo_uri": &registration.LogoURI, "client_uri": &registration.ClientURI} {
		value, present := request[field]
		if !present || value == nil {
			continue
		}
		text, ok := value.(string)
		if !ok || len(text) > 2048 || !webURL(text) {
			return registration, invalidMetadata, fmt.Sprintf("The %s field must be a valid URL.", strings.ReplaceAll(field, "_", " "))
		}
		*target = text
	}

	if registration.Name == "" {
		registration.Name = "MCP Client"
		if parsed, err := url.Parse(registration.RedirectURIs[0]); err == nil && parsed.Hostname() != "" {
			registration.Name = parsed.Hostname()
		}
	}

	return registration, "", ""
}

// checkRedirectURI describes why uri may not be registered, or is "".
func (o *OAuthServer) checkRedirectURI(uri string) string {
	parsed, err := url.Parse(uri)
	if err != nil || parsed.Scheme == "" || parsed.User != nil {
		return " is not a valid URL."
	}

	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		if !slices.Contains(o.CustomSchemes, parsed.Scheme) || parsed.Host == "" {
			return " is not a valid URL."
		}
		return ""
	}
	if !webURL(uri) {
		return " is not a valid URL."
	}

	if slices.Contains(o.RedirectDomains, "*") {
		return ""
	}
	if parsed.Scheme == "http" && isLoopbackHost(parsed.Hostname()) {
		for _, domain := range o.RedirectDomains {
			host := strings.TrimRight(domain, "/")
			if _, after, found := strings.Cut(host, "://"); found {
				host = after
			}
			if isLoopbackHost(strings.Trim(host, "[]")) || host == "[::1]" {
				return ""
			}
		}
	}
	for _, domain := range o.RedirectDomains {
		if strings.HasPrefix(uri, strings.TrimRight(domain, "/")+"/") {
			return ""
		}
	}

	return " is not a permitted redirect domain."
}

func webURL(text string) bool {
	parsed, err := url.Parse(text)

	return err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host != "" && parsed.User == nil
}

func isLoopbackHost(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

func orSlice(values, fallback []string) []string {
	if len(values) == 0 {
		return fallback
	}

	return values
}
