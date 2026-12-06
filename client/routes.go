package client

import (
	"slices"
	"strings"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

// CallbackHandler receives the tokens a user authorized a named client
// with, such as to store them for the user, and returns the response to
// send them. Returning nil redirects to returnTo, or to / without one.
type CallbackHandler func(r *web.Request, client string, token *TokenSet, returnTo string) *web.Response

// OAuthRoute is the OAuth routes of one named web client of a [Manager].
type OAuthRoute struct {
	// Client is the client's name.
	Client string
	// Handler receives the tokens. Without one, the callback only redirects.
	Handler CallbackHandler
	// Middleware runs on the connect and callback routes, after the web
	// middleware, such as authentication.
	Middleware []web.Middleware
	// ConnectPath defaults to /mcp/{client}/connect.
	ConnectPath string
	// CallbackPath defaults to /mcp/oauth/{client}/callback.
	CallbackPath string
	// ClientMetadataPath defaults to /mcp/oauth/{client}/client-metadata.json.
	ClientMetadataPath string
	// ClientMetadata adds to the client ID metadata document, such as a
	// logo_uri or more redirect_uris.
	ClientMetadata map[string]any
}

// OAuthRoutes is a package that lets users authorize named web clients of a
// [Manager] with OAuth, registering for each client:
//
//   - GET /mcp/{client}/connect, named mcp.oauth.{client}.connect, which
//     redirects to the authorization server. It accepts the resource_metadata
//     and scope of an [AuthorizationRequiredError.Query].
//   - GET /mcp/oauth/{client}/callback, named mcp.oauth.{client}.callback,
//     where the user comes back, which exchanges the code for tokens and
//     passes them to the route's Handler.
//   - GET /mcp/oauth/{client}/client-metadata.json, named
//     mcp.oauth.{client}.client-metadata, the client ID metadata document
//     that identifies the client to authorization servers that support one.
//
// The connect and callback routes run with the web middleware, which starts
// the session that keeps the pending authorization. Install it with
// laravel.Options.Packages:
//
//	client.NewOAuthRoutes(manager, client.OAuthRoute{Client: "linear", Handler: storeToken})
type OAuthRoutes struct {
	manager *Manager
	routes  []OAuthRoute
}

// NewOAuthRoutes returns the package registering routes for clients of
// manager.
func NewOAuthRoutes(manager *Manager, routes ...OAuthRoute) *OAuthRoutes {
	return &OAuthRoutes{manager: manager, routes: routes}
}

// Register registers the routes in an application.
func (p *OAuthRoutes) Register(app *laravel.Registrar) error {
	for _, route := range p.routes {
		if route.Client == "" {
			return clientErrorf("An OAuth route needs the name of its client.")
		}
	}

	app.Web(func(router *routing.Router, _ *config.Config) {
		for _, route := range p.routes {
			name := route.Client
			router.Get(orPath(route.ConnectPath, "/mcp/"+name+"/connect"), p.connect(name)).
				Name("mcp.oauth." + name + ".connect").
				Middleware(route.Middleware...)
			router.Get(orPath(route.CallbackPath, "/mcp/oauth/"+name+"/callback"), p.callback(route)).
				Name("mcp.oauth." + name + ".callback").
				Middleware(route.Middleware...)
		}
	})
	app.Bare(func(router *routing.Router, _ *config.Config) {
		for _, route := range p.routes {
			router.Get(orPath(route.ClientMetadataPath, "/mcp/oauth/"+route.Client+"/client-metadata.json"), clientMetadata(route)).
				Name("mcp.oauth." + route.Client + ".client-metadata")
		}
	})

	return nil
}

func (p *OAuthRoutes) oauthClient(name string, options ...OAuthOption) (*OAuthClient, error) {
	client, err := p.manager.Client(name)
	if err != nil {
		return nil, err
	}

	return client.OAuth(options...)
}

func (p *OAuthRoutes) connect(name string) web.Handler {
	return func(r *web.Request) *web.Response {
		query := r.URL.Query()
		var options []OAuthOption
		if metadata := query.Get("resource_metadata"); metadata != "" {
			options = append(options, WithResourceMetadataURL(metadata))
		}
		if scope := query.Get("scope"); scope != "" {
			options = append(options, WithChallengeScope(scope))
		}

		oauth, err := p.oauthClient(name, options...)
		if err != nil {
			return web.Fail(err)
		}

		return oauth.Redirect(r, "")
	}
}

func (p *OAuthRoutes) callback(route OAuthRoute) web.Handler {
	return func(r *web.Request) *web.Response {
		oauth, err := p.oauthClient(route.Client)
		if err != nil {
			return web.Fail(err)
		}
		token, returnTo, err := oauth.Callback(r)
		if err != nil {
			return web.Fail(err)
		}

		if route.Handler != nil {
			if res := route.Handler(r, route.Client, token, returnTo); res != nil {
				return res
			}
		}
		if returnTo == "" {
			returnTo = "/"
		}

		return web.Redirect(returnTo)
	}
}

// clientMetadata answers with the client ID metadata document, which public
// caches may keep for an hour.
func clientMetadata(route OAuthRoute) web.Handler {
	return func(r *web.Request) *web.Response {
		cfg := config.From(r)
		name := route.Client
		document := map[string]any{
			"client_name":    strings.TrimSpace(cfg.App.Name + " MCP Client"),
			"client_uri":     strings.TrimRight(cfg.App.URL, "/"),
			"grant_types":    []string{"authorization_code", "refresh_token"},
			"response_types": []string{"code"},
		}
		for key, value := range route.ClientMetadata {
			switch key {
			case "client_secret", "client_secret_expires_at", "registration_access_token":
				continue
			}
			document[key] = value
		}

		redirects := []string{canonicalRouteURL(r, "mcp.oauth."+name+".callback")}
		for _, uri := range stringsOf(anyList(route.ClientMetadata["redirect_uris"])) {
			if !slices.Contains(redirects, uri) {
				redirects = append(redirects, uri)
			}
		}
		document["client_id"] = canonicalRouteURL(r, "mcp.oauth."+name+".client-metadata")
		document["redirect_uris"] = redirects
		document["token_endpoint_auth_method"] = AuthMethodNone

		return web.JSON(document).WithHeader("Cache-Control", "max-age=3600, public")
	}
}

// anyList is a list of strings as decoded JSON has it.
func anyList(value any) any {
	if list, ok := value.([]string); ok {
		converted := make([]any, len(list))
		for i, item := range list {
			converted[i] = item
		}
		return converted
	}

	return value
}

func orPath(path, fallback string) string {
	if path == "" {
		return fallback
	}

	return "/" + strings.TrimLeft(path, "/")
}
