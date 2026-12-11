package mcp

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"time"
)

// Server is an MCP server: the tools, resources, and prompts one endpoint
// offers.
//
//	func Weather() *mcp.Server {
//		return &mcp.Server{
//			Name:         "Weather Server",
//			Version:      "1.0.0",
//			Instructions: "Call current-weather before answering questions about today's weather.",
//			Tools:        []mcp.Tool{CurrentWeatherTool{}},
//			Resources:    []mcp.Resource{WeatherGuidelinesResource{}},
//			Prompts:      []mcp.Prompt{DescribeWeatherPrompt{}},
//		}
//	}
//
// Tools, resources, and prompts are listed in the order given, which keeps
// listings stable for clients that cache them. Don't change a server once
// it's serving.
type Server struct {
	Name string
	// Version defaults to 0.0.1.
	Version string
	// Title is the name clients show, if it differs from Name.
	Title       string
	Description string
	WebsiteURL  string
	// Instructions is guidance clients may add to the model's system prompt:
	// where to start, and in what order to call things. Don't repeat the
	// tools' descriptions.
	Instructions string
	// Icons are the server's icons. Clients pick the first one they can show,
	// so put a square PNG first.
	Icons []Icon

	Tools     []Tool
	Resources []Resource
	Prompts   []Prompt
	// Skills are instructions and files agents load when a task calls for
	// them, listed with skills/list and read as skill:// resources.
	Skills []Skill
	// SkillsFor adds skills built for each request, such as ones kept in a
	// database or written for the caller, as laravel/mcp's Server::boot()
	// adds them with Skill::make. It runs whenever skills are listed or read.
	// An error is reported, and the caller gets Skills alone.
	SkillsFor func(r *Request) ([]Skill, error)

	// PageSize is how many tools, resources, prompts, or skills one page of a
	// listing holds when the client doesn't ask for a size with per_page. It
	// defaults to 50.
	PageSize int
	// MaxPageSize caps the page size a client may ask for with per_page. It
	// defaults to 50, or PageSize when that's larger.
	MaxPageSize int
	// Cache is how long clients may cache discovery, listings, and resource
	// reads. It defaults to private, for zero milliseconds.
	Cache Cacheable
	// CacheMethods overrides Cache for one method's results, such as
	// tools/list. A resource's own Cache method wins over both.
	CacheMethods map[string]Cacheable
	// Extensions advertise support for extensions, with their settings. The
	// server adds io.modelcontextprotocol/ui when it has an app resource and
	// io.modelcontextprotocol/skills when it has skills.
	Extensions map[string]any
	// Capabilities are added to the capabilities the server advertises, such
	// as {"logging": {}}, or replace one of them, such as
	// {"tools": {"listChanged": true}}.
	Capabilities map[string]any

	// ValidateInput checks every tool call's arguments against the tool's
	// input schema before the tool runs: types, required properties, enums,
	// bounds, patterns, and additional properties. The model sees each
	// problem in a tool error. Tools still apply their own rules with
	// Request.Validate.
	ValidateInput bool

	// AuthorizeTool checks every tool call before the tool runs, such as for
	// the scopes of the caller's access token. An error refuses the call: the
	// model sees its message in a tool error, as it would see the tool's own
	// error, and the tool's Handle never runs.
	//
	// It also runs over stdio and in tests, where r.HTTP() is nil.
	AuthorizeTool func(r *Request, tool ToolInfo) error
}

// primitiveName matches the tool and prompt names the MCP specification
// allows.
var primitiveName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

// Check reports what keeps the server from serving, such as two tools with
// one name or a URI template that doesn't parse. Applications check their
// servers when they start.
func (s *Server) Check() error {
	var problems []error
	tools := map[string]bool{}
	for _, tool := range s.Tools {
		name := ToolName(tool)
		if tools[name] {
			problems = append(problems, fmt.Errorf("the MCP server %q has two tools named %q", s.Name, name))
		}
		tools[name] = true
		if !primitiveName.MatchString(name) {
			problems = append(problems, fmt.Errorf("the MCP server %q: the tool name %q must be 1 to 128 letters, digits, underscores, dashes, or dots", s.Name, name))
		}
		if catalog, ok := tool.(interface{ check() error }); ok {
			if err := catalog.check(); err != nil {
				problems = append(problems, fmt.Errorf("the MCP server %q: %w", s.Name, err))
			}
		}
		if _, err := MirroredParameters(toolSchema(tool).inputSchema()); err != nil {
			problems = append(problems, fmt.Errorf("the MCP server %q: the tool %q: %w", s.Name, name, err))
		}
	}

	prompts := map[string]bool{}
	for _, prompt := range s.Prompts {
		name := PromptName(prompt)
		if prompts[name] {
			problems = append(problems, fmt.Errorf("the MCP server %q has two prompts named %q", s.Name, name))
		}
		prompts[name] = true
		if !primitiveName.MatchString(name) {
			problems = append(problems, fmt.Errorf("the MCP server %q: the prompt name %q must be 1 to 128 letters, digits, underscores, dashes, or dots", s.Name, name))
		}
	}

	for _, resource := range s.Resources {
		if annotated, ok := resource.(interface{ Annotations() Annotations }); ok {
			if err := annotated.Annotations().check(); err != nil {
				problems = append(problems, fmt.Errorf("the MCP server %q: the resource %q: %w", s.Name, resourceName(resource), err))
			}
		}
		if templated, ok := resource.(interface{ URITemplate() string }); ok {
			if _, err := ParseURITemplate(templated.URITemplate()); err != nil {
				problems = append(problems, fmt.Errorf("the MCP server %q: %w", s.Name, err))
			}
		}
	}

	return errors.Join(problems...)
}

func (s *Server) version() string {
	if s.Version == "" {
		return "0.0.1"
	}

	return s.Version
}

func (s *Server) pageSize() int {
	if s.PageSize < 1 {
		return 50
	}

	return s.PageSize
}

func (s *Server) maxPageSize() int {
	if s.MaxPageSize < 1 {
		return max(50, s.pageSize())
	}

	return s.MaxPageSize
}

// completes reports whether any prompt or resource suggests argument values,
// which is when the server offers completions.
func (s *Server) completes() bool {
	for _, prompt := range s.Prompts {
		if _, ok := prompt.(completer); ok {
			return true
		}
	}
	for _, resource := range s.Resources {
		if _, ok := resource.(completer); ok {
			return true
		}
	}

	return false
}

// implementation is the server as a client sees it, in serverInfo.
func (s *Server) implementation(ctx context.Context) message {
	info := message{"name": s.Name, "version": s.version()}
	if s.Title != "" {
		info["title"] = s.Title
	}
	if s.Description != "" {
		info["description"] = s.Description
	}
	if s.WebsiteURL != "" {
		info["websiteUrl"] = s.WebsiteURL
	}
	if len(s.Icons) > 0 {
		info["icons"] = icons(ctx, s.Icons)
	}

	return info
}

func (s *Server) capabilities() message {
	capabilities := message{
		"tools":     message{"listChanged": false},
		"resources": message{"listChanged": false, "subscribe": false},
		"prompts":   message{"listChanged": false},
	}
	if s.completes() {
		capabilities["completions"] = message{}
	}
	if extensions := s.extensions(); len(extensions) > 0 {
		capabilities["extensions"] = extensions
	}
	maps.Copy(capabilities, s.Capabilities)

	return capabilities
}

// extensions are the extensions the server supports: its own, and those its
// primitives need.
func (s *Server) extensions() map[string]any {
	extensions := maps.Clone(s.Extensions)
	if extensions == nil {
		extensions = map[string]any{}
	}
	if _, ok := extensions[AppExtension]; !ok && s.hasApps() {
		extensions[AppExtension] = message{}
	}
	if _, ok := extensions[SkillExtension]; !ok && s.hasSkills() {
		extensions[SkillExtension] = message{}
	}

	return extensions
}

func (s *Server) tool(name string) (Tool, bool) {
	for _, tool := range s.Tools {
		if ToolName(tool) == name {
			return tool, true
		}
	}

	return nil, false
}

// CacheScope says who may cache a result: only the same authorization
// context, or anyone.
type CacheScope string

const (
	CachePrivateScope CacheScope = "private"
	CachePublicScope  CacheScope = "public"
)

// Cacheable is a hint for how long clients may cache a result. Clients decide
// whether to follow it.
type Cacheable struct {
	TTL time.Duration
	// Scope defaults to private.
	Scope CacheScope
}

// CachePublic lets anyone, such as a shared gateway, cache a result for ttl,
// for results that don't depend on the user.
func CachePublic(ttl time.Duration) Cacheable {
	return Cacheable{TTL: ttl, Scope: CachePublicScope}
}

// CachePrivate lets only the same authorization context cache a result for
// ttl.
func CachePrivate(ttl time.Duration) Cacheable {
	return Cacheable{TTL: ttl, Scope: CachePrivateScope}
}

func (c Cacheable) addTo(result message) {
	result["ttlMs"] = c.TTL.Milliseconds()
	result["cacheScope"] = orDefault(string(c.Scope), string(CachePrivateScope))
}
