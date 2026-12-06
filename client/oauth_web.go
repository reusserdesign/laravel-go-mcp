package client

import (
	"crypto/sha1"
	"encoding/hex"
	"net/url"
	"strings"

	"go.laravel.com/config"
	"go.laravel.com/urls"
	"go.laravel.com/web"
)

// WithOAuthOptions configures the OAuth clients [Client.OAuth] returns, such
// as with [WithResolver] or [WithOAuthHTTPClient].
func WithOAuthOptions(options ...OAuthOption) Option {
	return func(s *settings) { s.oauthOptions = append(s.oauthOptions, options...) }
}

// OAuth returns an OAuth client for the web client's server, configured by
// [WithOAuth]. Pass [WithResourceMetadataURL] and [WithChallengeScope] with
// what an [AuthorizationRequiredError] carried, to authorize as the server
// asked. OAuth requests go through the client's [WithHTTPClient].
func (c *Client) OAuth(options ...OAuthOption) (*OAuthClient, error) {
	if c.web == nil {
		return nil, oauthErrorf("MCP client [%s] does not support OAuth.", c.name)
	}
	if c.oauth == nil {
		return nil, oauthErrorf("No OAuth configuration found. Configure the client with WithOAuth before calling OAuth.")
	}

	all := []OAuthOption{WithResourceHeaders(c.web.Headers())}
	if c.settings.httpClient != nil {
		all = append(all, WithOAuthHTTPClient(c.settings.httpClient))
	}
	all = append(all, c.settings.oauthOptions...)
	all = append(all, options...)

	o := NewOAuthClient(c.web.URL(), *c.oauth, all...)
	o.clientName = c.name

	return o, nil
}

// Redirect starts the authorization code flow for the user of r: it keeps
// the pending authorization in the session and redirects to the
// authorization server. For a client a [Manager] names, the redirect URI and
// the client ID metadata document default to the routes of [OAuthRoutes].
// The route needs the StartSession middleware, which web routes have.
func (o *OAuthClient) Redirect(r *web.Request, returnTo string) *web.Response {
	if !r.HasSession() {
		return web.Fail(oauthErrorf("Authorizing with OAuth needs a session: add the StartSession middleware to the route."))
	}

	scoped := o.forRequest(r)
	authorization, err := scoped.Authorize(r, returnTo)
	if err != nil {
		return web.Fail(err)
	}
	r.Session().Put(o.sessionKey(), authorization.Pending)

	return web.Redirect(authorization.URL)
}

// Callback finishes the authorization code flow when the authorization
// server sends the user of r back: it checks the request against the pending
// authorization in the session and exchanges the code for tokens. It returns
// them with the returnTo that [OAuthClient.Redirect] was given.
func (o *OAuthClient) Callback(r *web.Request) (*TokenSet, string, error) {
	if !r.HasSession() {
		return nil, "", oauthErrorf("Authorizing with OAuth needs a session: add the StartSession middleware to the route.")
	}
	query := r.URL.Query()
	if query.Get("error") != "" || query.Get("code") == "" {
		_, err := o.validateCallback(PendingAuthorization{}, query)
		return nil, "", err
	}

	pending, ok := r.Session().Value[PendingAuthorization](o.sessionKey())
	if !ok {
		return nil, "", oauthErrorf("No pending OAuth authorization was found in the session.")
	}
	code, err := o.validateCallback(pending, query)
	if err != nil {
		return nil, "", err
	}
	r.Session().Forget(o.sessionKey())

	token, err := o.exchangeCode(r, pending, code)
	if err != nil {
		return nil, "", err
	}
	if strings.TrimSpace(pending.Scope) != "" {
		r.Session().Put(o.requestedScopeKey(), pending.Scope)
	}

	return token, pending.ReturnTo, nil
}

// forRequest is the client with what r's application knows: the canonical
// URLs of its OAuth routes, and the scope asked for before.
func (o *OAuthClient) forRequest(r *web.Request) *OAuthClient {
	o.mu.Lock()
	scoped := &OAuthClient{
		config:              o.config,
		resourceURL:         o.resourceURL,
		resourceMetadataURL: o.resourceMetadataURL,
		challengeScope:      o.challengeScope,
		clientIDMetadataURL: o.clientIDMetadataURL,
		resourceHeaders:     o.resourceHeaders,
		requestedScope:      o.requestedScope,
		clientName:          o.clientName,
		discovery:           o.discovery,
		discovered:          o.discovered,
	}
	o.mu.Unlock()

	if scoped.clientName != "" {
		if scoped.config.RedirectURI == "" {
			scoped.config.RedirectURI = canonicalRouteURL(r, "mcp.oauth."+scoped.clientName+".callback")
		}
		if scoped.clientIDMetadataURL == "" {
			scoped.clientIDMetadataURL = canonicalRouteURL(r, "mcp.oauth."+scoped.clientName+".client-metadata")
		}
	}
	if requested, ok := r.Session().Value[string](o.requestedScopeKey()); ok && scoped.requestedScope == "" {
		scoped.requestedScope = requested
	}

	return scoped
}

// canonicalRouteURL is the URL of the named route at APP_URL, or at the
// request's host without one, or empty when there's no such route.
func canonicalRouteURL(r *web.Request, name string) string {
	if !urls.Has(r, name) {
		return ""
	}
	link, err := urls.Route(r, name)
	if err != nil {
		return ""
	}
	root := strings.TrimRight(config.From(r).App.URL, "/")
	if root == "" {
		return link
	}
	parsed, err := url.Parse(link)
	if err != nil {
		return link
	}
	relative := parsed.EscapedPath()
	if parsed.RawQuery != "" {
		relative += "?" + parsed.RawQuery
	}

	return root + relative
}

func (o *OAuthClient) sessionKey() string {
	return "mcp.oauth." + sha1Hex(o.resourceURL)
}

func (o *OAuthClient) requestedScopeKey() string {
	return "mcp.oauth.requested-scope." + sha1Hex(o.resourceURL)
}

func sha1Hex(value string) string {
	sum := sha1.Sum([]byte(value))

	return hex.EncodeToString(sum[:])
}
