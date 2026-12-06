// Package mcp serves Model Context Protocol servers from a Laravel for Go
// application, so AI clients such as Claude can call its tools, read its
// resources, and use its prompts.
//
// A [Server] collects [Tool]s, [Resource]s, and [Prompt]s. The package
// serves it over Streamable HTTP at a path, over stdio as mcp:start {handle},
// or both:
//
//	Packages: []laravel.Package{
//		mcp.New(
//			mcp.Web("/mcp/weather", mcpservers.Weather(), auth.Via(apitokens.User)),
//			mcp.Local("weather", mcpservers.Weather()),
//		),
//	},
//
// The servers speak protocol version 2026-07-28, which is stateless: every
// request carries its version and the client's capabilities, and
// server/discover describes the server. Clients of 2025-03-26 through
// 2025-11-25 connect with initialize and are served without sessions.
//
// On HTTP, a call answers with JSON, or with a server-sent event stream once
// it reports progress through [Request.Progress] or [Request.Notify].
//
// Authenticate web servers with the application's own middleware, such as
// auth.Via with a bearer token guard, and read the user with [Request.User].
// To have clients get tokens from an OAuth authorization server, set
// MCP_AUTHORIZATION_SERVERS, which publishes the protected resource metadata
// MCP clients look for. Check each tool call, such as against the token's
// scopes, with [Server.AuthorizeTool].
//
// A server may also offer [Skill]s, MCP Apps (resources with an App
// method, see [AppMeta]), and a [ToolSearch] catalog. The make:mcp-*
// commands write new servers and primitives, mcp:list lists the servers,
// and [OAuth] makes the application the authorization server for them.
//
// Connect to other MCP servers with the client package, and test servers
// with the mcptest package.
package mcp

import (
	"errors"
	"fmt"
	"strings"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

// Config is the package's settings, read from the environment:
//
//	# Web pages on these origins may call MCP endpoints, besides the application's own.
//	MCP_ALLOWED_ORIGINS=https://inspector.example.com
//
//	# Where clients get access tokens. Setting it publishes OAuth protected resource metadata.
//	MCP_AUTHORIZATION_SERVERS=https://app.example.com
//	MCP_SCOPES=mcp:read,mcp:write
//
// Lists are separated by commas or spaces.
type Config struct {
	// AllowedOrigins are the origins whose web pages may call the MCP
	// endpoints, besides the application's own. * allows any.
	AllowedOrigins []string
	// AuthorizationServers are the OAuth authorization servers that issue
	// access tokens for the MCP endpoints, such as https://app.example.com.
	// When set, /.well-known/oauth-protected-resource names them and a 401
	// points clients there.
	AuthorizationServers []string
	// Scopes are the scopes the protected resource metadata advertises.
	Scopes []string
	// ResourceMetadataURL, when set, is the protected resource metadata URL
	// a 401 points clients to, such as one on another host. Returning ""
	// falls back to the package's own.
	ResourceMetadataURL func(r *web.Request) string
}

// Servers are the MCP servers an application serves: web servers answer POST
// requests at a path, and local servers run over stdio with
// mcp:start {handle}. Install them with laravel.Options.Packages.
type Servers struct {
	web       []webServer
	local     map[string]*Server
	handles   []string
	configure []func(cfg *Config)
	oauth     *OAuthServer
}

type webServer struct {
	path       string
	server     *Server
	middleware []web.Middleware
}

// Option adds a server to [New], or changes its settings.
type Option func(s *Servers)

// New returns the package, serving the servers that options add.
func New(options ...Option) *Servers {
	s := &Servers{local: map[string]*Server{}}
	for _, option := range options {
		option(s)
	}

	return s
}

// Web serves server over Streamable HTTP at path, behind middleware such as
// authentication and rate limiting. The route is bare: it runs no session or
// CSRF middleware, and has no prefix.
func Web(path string, server *Server, middleware ...web.Middleware) Option {
	return func(s *Servers) {
		s.web = append(s.web, webServer{path: "/" + strings.TrimLeft(path, "/"), server: server, middleware: middleware})
	}
}

// Local serves server over stdio as mcp:start {handle}, for clients that
// start it as a subprocess, such as coding agents on a developer's machine.
func Local(handle string, server *Server) Option {
	return func(s *Servers) {
		if _, ok := s.local[handle]; !ok {
			s.handles = append(s.handles, handle)
		}
		s.local[handle] = server
	}
}

// Configure changes the settings after the package reads them from the
// environment.
func Configure(change func(cfg *Config)) Option {
	return func(s *Servers) {
		s.configure = append(s.configure, change)
	}
}

// Register installs the package in an application.
func (s *Servers) Register(app *laravel.Registrar) error {
	cfg := Config{
		AllowedOrigins:       list(app.Env(), "MCP_ALLOWED_ORIGINS"),
		AuthorizationServers: list(app.Env(), "MCP_AUTHORIZATION_SERVERS"),
		Scopes:               list(app.Env(), "MCP_SCOPES"),
	}
	for _, change := range s.configure {
		change(&cfg)
	}
	if s.oauth != nil {
		s.oauth.defaults(&cfg, func(name string) []string { return list(app.Env(), name) })
	}

	if err := s.check(); err != nil {
		return err
	}

	app.Commands(&Start{servers: s}, &Inspector{servers: s}, &List{servers: s})
	app.Commands(makeCommands()...)
	app.ViewFuncs(viewFuncs)
	app.Bare(func(route *routing.Router, _ *config.Config) {
		s.routes(route, cfg)
	})

	return nil
}

func (s *Servers) check() error {
	var problems []error
	paths := map[string]bool{}
	for _, w := range s.web {
		if paths[w.path] {
			problems = append(problems, fmt.Errorf("two MCP servers are served at %s", w.path))
		}
		paths[w.path] = true
		problems = append(problems, w.server.Check())
	}
	for _, handle := range s.handles {
		if handle == "" || strings.ContainsAny(handle, " \t\n") {
			problems = append(problems, fmt.Errorf("the local MCP server handle %q must be one word", handle))
		}
		problems = append(problems, s.local[handle].Check())
	}

	return errors.Join(problems...)
}

func (s *Servers) routes(route *routing.Router, cfg Config) {
	protected := len(cfg.AuthorizationServers) > 0 || s.oauth != nil

	var paths []string
	for _, w := range s.web {
		paths = append(paths, w.path)
		e := endpoint{server: w.server, config: cfg, oauth: s.oauth}
		middleware := append([]web.Middleware{advertiseProtectedResource{protected: protected, scopes: cfg.Scopes, resolve: cfg.ResourceMetadataURL}, readMessage{}}, w.middleware...)
		route.Post(w.path, e.handle).Middleware(middleware...).Name(routeName(w.path))

		if protected {
			route.Get(metadataPath+w.path, e.protectedResourceMetadata(w.path))
		}
	}

	if protected {
		route.Get(metadataPath, endpoint{config: cfg, oauth: s.oauth}.protectedResourceMetadata("/")).Name("mcp.oauth.protected-resource")
	}
	if s.oauth != nil {
		s.oauth.routes(route, paths)
	}
}

// routeName is the name of a web server's route: mcp.weather for
// /mcp/weather, and mcp.ai.weather for /ai/weather.
func routeName(path string) string {
	var segments []string
	for segment := range strings.SplitSeq(strings.Trim(path, "/"), "/") {
		if segment = strings.Trim(segment, "{}?"); segment != "" {
			segments = append(segments, segment)
		}
	}
	if len(segments) == 0 || segments[0] != "mcp" {
		segments = append([]string{"mcp"}, segments...)
	}

	return strings.Join(segments, ".")
}

// list reads a list separated by commas or spaces.
func list(env *config.Env, name string) []string {
	value, _ := env.Lookup(name)

	return strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ' ' })
}
