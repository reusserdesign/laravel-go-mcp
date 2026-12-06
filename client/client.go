package client

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	mcp "github.com/reusserdesign/laravel-go-mcp"
)

// Client is a connection to one MCP server. It connects on first use,
// negotiating the newest protocol version both sides speak, and reconnects
// when a request fails or a legacy session expires. It's safe for concurrent
// use; requests to the server are sent one at a time.
//
// Errors are *mcp.RPCError when the server answered with a JSON-RPC error,
// and otherwise match *ClientError, or a more specific type such as
// *AuthorizationRequiredError, with errors.As.
type Client struct {
	name      string
	transport Transport
	web       *HTTPTransport
	oauth     *OAuthConfig
	settings  settings
	protocol  *protocol
	err       error

	mu    sync.Mutex
	tools map[string]*Tool
}

// settings are what options configure.
type settings struct {
	info         Implementation
	token        string
	tokenSource  TokenSource
	headers      map[string]string
	httpClient   *http.Client
	env          map[string]string
	timeout      *time.Duration
	version      string
	only         []string
	onlySet      bool
	except       []string
	cache        Cache
	partition    string
	oauth        *OAuthConfig
	oauthOptions []OAuthOption
	errs         []error
}

// Option configures a [Client].
type Option func(s *settings)

// WithClientInfo is the name and version the client tells servers. It
// defaults to Laravel MCP Client 0.0.1.
func WithClientInfo(name, version string) Option {
	return func(s *settings) { s.info.Name, s.info.Version = name, version }
}

// WithToken sends token as a bearer token to a web server.
func WithToken(token string) Option {
	return func(s *settings) { s.token, s.tokenSource = token, nil }
}

// WithTokenSource sends the source's token as a bearer token to a web
// server, asking it for every request, such as one from
// [OAuthClient.TokenSource] that refreshes an expiring token.
func WithTokenSource(source TokenSource) Option {
	return func(s *settings) { s.token, s.tokenSource = "", source }
}

// WithHeaders sends headers to a web server with every request. They may
// replace default headers such as Authorization, but never a header the
// protocol owns, which start with Mcp-.
func WithHeaders(headers map[string]string) Option {
	return func(s *settings) {
		if s.headers == nil {
			s.headers = map[string]string{}
		}
		maps.Copy(s.headers, headers)
	}
}

// WithHTTPClient sends a web server's requests through client. Redirects are
// never followed whatever its policy.
func WithHTTPClient(client *http.Client) Option {
	return func(s *settings) { s.httpClient = client }
}

// WithEnv adds environment variables to a local server's process.
func WithEnv(env map[string]string) Option {
	return func(s *settings) {
		if s.env == nil {
			s.env = map[string]string{}
		}
		maps.Copy(s.env, env)
	}
}

// WithTimeout is how long to wait for each response. It defaults to 30
// seconds; zero waits as long as the request's context allows.
func WithTimeout(timeout time.Duration) Option {
	return func(s *settings) { s.timeout = &timeout }
}

// WithProtocolVersion pins the protocol version, which the server must then
// agree to: 2026-07-28 connects through server/discover without probing, and
// an earlier version through initialize. A version the client doesn't speak
// fails every request.
func WithProtocolVersion(version string) Option {
	return func(s *settings) {
		if version != "" && !supported(version) {
			s.errs = append(s.errs, clientErrorf("This client does not support protocol version [%s]. It supports [%s].",
				version, strings.Join(SupportedProtocolVersions, ", ")))
			return
		}
		s.version = version
	}
}

// OnlyTools offers only the tools whose names match a pattern, in which *
// matches anything, such as "github-*".
func OnlyTools(patterns ...string) Option {
	return func(s *settings) { s.only, s.onlySet = patterns, true }
}

// ExceptTools hides the tools whose names match a pattern, in which *
// matches anything, and refuses to call them.
func ExceptTools(patterns ...string) Option {
	return func(s *settings) { s.except = patterns }
}

// WithCache caches the results servers mark cacheable in cache, for as long
// as their ttlMs says, at most [MaxCacheTTL]. Results the server marks public
// are shared by every client of the server; others only by clients with the
// same credentials.
func WithCache(cache Cache) Option {
	return func(s *settings) { s.cache = cache }
}

// WithCachePartition keeps the client's private cached results apart from
// those of other clients with the same credentials, such as one partition
// per user of a shared token.
func WithCachePartition(partition string) Option {
	return func(s *settings) { s.partition = partition }
}

// WithOAuth lets a web client get access tokens from the server's
// authorization server, through [Client.OAuth].
func WithOAuth(config OAuthConfig) Option {
	return func(s *settings) {
		copied := config
		s.oauth = &copied
	}
}

// Web returns a client of the MCP server at url, over Streamable HTTP.
func Web(url string, options ...Option) *Client {
	transport := NewHTTPTransport(url)

	return newClient(transport, options)
}

// Local returns a client of a local MCP server it starts as command with
// args, over stdio.
func Local(command string, args []string, options ...Option) *Client {
	transport := NewStdioTransport(command, args...)

	return newClient(transport, options)
}

// New returns a client that reaches its server through transport. The
// options for web servers apply when it's an [*HTTPTransport], and WithEnv
// when it's a [*StdioTransport].
func New(transport Transport, options ...Option) *Client {
	return newClient(transport, options)
}

func newClient(transport Transport, options []Option) *Client {
	s := settings{info: Implementation{Name: "Laravel MCP Client", Version: "0.0.1"}}
	for _, option := range options {
		option(&s)
	}

	c := &Client{transport: transport, settings: s, oauth: s.oauth, err: errors.Join(s.errs...)}
	switch t := transport.(type) {
	case *HTTPTransport:
		c.web = t
		if s.httpClient != nil {
			t.SetHTTPClient(s.httpClient)
		}
		if s.tokenSource != nil {
			t.SetTokenSource(s.tokenSource)
		} else if s.token != "" {
			t.SetToken(s.token)
		}
		if s.headers != nil {
			t.SetHeaders(s.headers)
		}
	case *StdioTransport:
		if s.env != nil {
			t.SetEnv(s.env)
		}
	}
	if timeouts, ok := transport.(Timeouts); ok && s.timeout != nil {
		timeouts.SetTimeout(*s.timeout)
	}

	c.protocol = newProtocol(transport, s.info)
	c.protocol.pinned = s.version
	if s.cache != nil {
		c.protocol.cache = &responseCache{store: s.cache, partition: s.partition}
	}

	return c
}

// Name is the name a [Manager] knows the client by, if any.
func (c *Client) Name() string { return c.name }

// Transport is the transport the client reaches its server through.
func (c *Client) Transport() Transport { return c.transport }

// Connect negotiates a protocol version with the server, unless the client
// is connected. Other methods connect on their own, so calling it is only
// needed to fail early.
func (c *Client) Connect(ctx context.Context) error {
	if c.err != nil {
		return c.err
	}

	return c.protocol.connect(ctx)
}

// Close disconnects, ending a legacy HTTP session or stopping a local
// server's process. The client connects again when it's next used.
func (c *Client) Close() error {
	return c.protocol.disconnect()
}

// Connected reports whether the client is connected.
func (c *Client) Connected() bool { return c.protocol.isConnected() }

// ProtocolVersion is the protocol version the client and server settled on,
// connecting first if need be.
func (c *Client) ProtocolVersion(ctx context.Context) (string, error) {
	conn, err := c.connection(ctx)
	if err != nil {
		return "", err
	}

	return conn.version, nil
}

// ServerInfo is the server's name and version, connecting first if need be.
// It's nil when a stateless server didn't say.
func (c *Client) ServerInfo(ctx context.Context) (*Implementation, error) {
	conn, err := c.connection(ctx)
	if err != nil {
		return nil, err
	}

	return conn.serverInfo(), nil
}

// Capabilities are the server's capabilities, connecting first if need be.
func (c *Client) Capabilities(ctx context.Context) (map[string]any, error) {
	conn, err := c.connection(ctx)
	if err != nil {
		return nil, err
	}

	return conn.capabilities(), nil
}

// Instructions are the server's guidance for models, connecting first if
// need be.
func (c *Client) Instructions(ctx context.Context) (string, error) {
	conn, err := c.connection(ctx)
	if err != nil {
		return "", err
	}

	return conn.instructions(), nil
}

// InitializeResult is how a legacy server answered initialize, or nil before
// connecting or with a stateless server.
func (c *Client) InitializeResult() *InitializeResult {
	if conn := c.protocol.connection(); conn != nil {
		return conn.initialize
	}

	return nil
}

// DiscoverResult is how a stateless server answered server/discover, or nil
// before connecting or with a legacy server.
func (c *Client) DiscoverResult() *DiscoverResult {
	if conn := c.protocol.connection(); conn != nil {
		return conn.discover
	}

	return nil
}

func (c *Client) connection(ctx context.Context) (*connection, error) {
	if err := c.Connect(ctx); err != nil {
		return nil, err
	}

	return c.protocol.connection(), nil
}

// Ping checks the server answers. The stateless protocol has no ping, as
// every request shows the server is alive, so with a stateless server it
// asks for server/discover, past any cache.
func (c *Client) Ping(ctx context.Context) error {
	conn, err := c.connection(ctx)
	if err != nil {
		return err
	}
	if modern(conn.version) {
		_, err = c.dispatch(ctx, request{method: "server/discover", params: map[string]any{}, uncached: true})
		return err
	}
	_, err = c.dispatch(ctx, request{method: "ping", params: map[string]any{}})

	return err
}

func (c *Client) dispatch(ctx context.Context, req request) (map[string]any, error) {
	if c.err != nil {
		return nil, c.err
	}

	return c.protocol.dispatch(ctx, req)
}

// AllowsTool reports whether the client offers and calls the tool named
// name, by [OnlyTools] and [ExceptTools].
func (c *Client) AllowsTool(name string) bool {
	return (!c.settings.onlySet || matchesAny(c.settings.only, name)) && !matchesAny(c.settings.except, name)
}

// Tools lists the server's tools the client allows, following every page
// unless [Limit] says otherwise. It remembers them, so [Client.CallTool]
// sends the headers their schemas mirror.
func (c *Client) Tools(ctx context.Context, options ...ListOption) ([]*Tool, error) {
	payloads, err := c.list(ctx, "tools/list", "tools", "tool", options)
	if err != nil {
		return nil, err
	}

	var tools []*Tool
	known := map[string]*Tool{}
	for _, payload := range payloads {
		tool, err := NewTool(c, payload)
		var mirror *mirrorError
		if errors.As(err, &mirror) {
			name, _ := payload["name"].(string)
			slog.WarnContext(ctx, fmt.Sprintf("Excluded the MCP tool [%s] from the tool list because %s.", name, mirror.err))
			continue
		}
		if err != nil {
			return nil, err
		}
		known[tool.Name] = tool
		if c.AllowsTool(tool.Name) {
			tools = append(tools, tool)
		}
	}

	c.mu.Lock()
	if c.tools == nil {
		c.tools = map[string]*Tool{}
	}
	maps.Copy(c.tools, known)
	c.mu.Unlock()

	return tools, nil
}

// Tool is the server's tool named name, listing the tools to find it.
func (c *Client) Tool(ctx context.Context, name string) (*Tool, error) {
	tools, err := c.Tools(ctx)
	if err != nil {
		return nil, err
	}
	for _, tool := range tools {
		if tool.Name == name {
			return tool, nil
		}
	}

	return nil, clientErrorf("MCP tool [%s] was not found.", name)
}

// CallTool calls the tool named name with arguments. When the client listed
// the tool, it sends the Mcp-Param-* headers its schema mirrors; when the
// server says the headers don't match, it lists the tools again and retries
// once if the headers would differ.
func (c *Client) CallTool(ctx context.Context, name string, arguments map[string]any) (*ToolResult, error) {
	c.mu.Lock()
	known := c.tools[name]
	c.mu.Unlock()

	return c.callTool(ctx, name, arguments, known)
}

func (c *Client) callTool(ctx context.Context, name string, arguments map[string]any, tool *Tool) (*ToolResult, error) {
	if !c.AllowsTool(name) {
		return nil, clientErrorf("MCP tool [%s] is not allowed on this client.", name)
	}
	if arguments == nil {
		arguments = map[string]any{}
	}

	var headers map[string]string
	if tool != nil {
		var err error
		if headers, err = tool.MirroredHeaders(arguments); err != nil {
			return nil, err
		}
	}

	result, err := c.sendToolCall(ctx, name, arguments, headers)
	var rpcErr *mcp.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != mcp.CodeHeaderMismatch {
		return result, err
	}

	if _, listErr := c.Tools(ctx); listErr != nil {
		return nil, err
	}
	c.mu.Lock()
	refreshed := c.tools[name]
	c.mu.Unlock()
	if refreshed == nil {
		return nil, err
	}
	retried, headerErr := refreshed.MirroredHeaders(arguments)
	if headerErr != nil || maps.Equal(retried, headers) || (len(retried) == 0 && len(headers) == 0) {
		return nil, err
	}

	return c.sendToolCall(ctx, name, arguments, retried)
}

func (c *Client) sendToolCall(ctx context.Context, name string, arguments map[string]any, headers map[string]string) (*ToolResult, error) {
	result, err := c.dispatch(ctx, request{
		method:  "tools/call",
		params:  map[string]any{"name": name, "arguments": arguments},
		headers: headers,
	})
	if err != nil {
		return nil, err
	}

	return toolResultFrom(result)
}

// Prompts lists the server's prompts, following every page unless [Limit]
// says otherwise.
func (c *Client) Prompts(ctx context.Context, options ...ListOption) ([]*Prompt, error) {
	payloads, err := c.list(ctx, "prompts/list", "prompts", "prompt", options)
	if err != nil {
		return nil, err
	}

	prompts := make([]*Prompt, 0, len(payloads))
	for _, payload := range payloads {
		prompt, err := promptFrom(payload)
		if err != nil {
			return nil, err
		}
		prompts = append(prompts, prompt)
	}

	return prompts, nil
}

// GetPrompt gets the prompt named name with arguments.
func (c *Client) GetPrompt(ctx context.Context, name string, arguments map[string]any) (*PromptResult, error) {
	if arguments == nil {
		arguments = map[string]any{}
	}
	result, err := c.dispatch(ctx, request{method: "prompts/get", params: map[string]any{"name": name, "arguments": arguments}})
	if err != nil {
		return nil, err
	}

	return promptResultFrom(result)
}

// Resources lists the server's resources, following every page unless
// [Limit] says otherwise.
func (c *Client) Resources(ctx context.Context, options ...ListOption) ([]*Resource, error) {
	payloads, err := c.list(ctx, "resources/list", "resources", "resource", options)
	if err != nil {
		return nil, err
	}

	resources := make([]*Resource, 0, len(payloads))
	for _, payload := range payloads {
		resource, err := resourceFrom(payload)
		if err != nil {
			return nil, err
		}
		resources = append(resources, resource)
	}

	return resources, nil
}

// ResourceTemplates lists the server's resource templates, following every
// page unless [Limit] says otherwise.
func (c *Client) ResourceTemplates(ctx context.Context, options ...ListOption) ([]*ResourceTemplate, error) {
	payloads, err := c.list(ctx, "resources/templates/list", "resourceTemplates", "resource template", options)
	if err != nil {
		return nil, err
	}

	templates := make([]*ResourceTemplate, 0, len(payloads))
	for _, payload := range payloads {
		template, err := resourceTemplateFrom(payload)
		if err != nil {
			return nil, err
		}
		templates = append(templates, template)
	}

	return templates, nil
}

// ReadResource reads the resource at uri.
func (c *Client) ReadResource(ctx context.Context, uri string) (*ResourceReadResult, error) {
	result, err := c.dispatch(ctx, request{method: "resources/read", params: map[string]any{"uri": uri}})
	if err != nil {
		return nil, err
	}

	return resourceReadResultFrom(result)
}

// ListOption changes how a list method pages through a listing.
type ListOption func(o *listOptions)

type listOptions struct {
	limit   int
	limited bool
	cursor  string
}

// Limit stops listing after n items. Zero lists nothing, and a negative n
// fails.
func Limit(n int) ListOption {
	return func(o *listOptions) { o.limit, o.limited = n, true }
}

// Cursor starts listing at a cursor from an earlier listing.
func Cursor(cursor string) ListOption {
	return func(o *listOptions) { o.cursor = cursor }
}

// list follows the pages of a listing, failing on a cursor the server
// repeats.
func (c *Client) list(ctx context.Context, method, key, singular string, options []ListOption) ([]map[string]any, error) {
	var o listOptions
	for _, option := range options {
		option(&o)
	}
	if o.limited && o.limit == 0 {
		return nil, nil
	}
	if o.limited && o.limit < 0 {
		return nil, clientErrorf("%s list limit must be greater than or equal to zero.", strings.ToUpper(singular[:1])+singular[1:])
	}

	var payloads []map[string]any
	cursor := o.cursor
	seen := map[string]bool{}
	for {
		params := map[string]any{}
		if cursor != "" {
			if seen[cursor] {
				return nil, clientErrorf("Repeated %s cursor [%s] received from server.", method, cursor)
			}
			seen[cursor] = true
			params["cursor"] = cursor
		}

		result, err := c.dispatch(ctx, request{method: method, params: params})
		if err != nil {
			return nil, err
		}
		page, ok := result[key].([]any)
		if !ok {
			return nil, clientErrorf("Invalid %s response from server.", method)
		}
		for _, item := range page {
			payload, ok := item.(map[string]any)
			if !ok {
				return nil, clientErrorf("Invalid %s payload from server.", singular)
			}
			if o.limited && len(payloads) >= o.limit {
				return payloads, nil
			}
			payloads = append(payloads, payload)
		}

		next, present := result["nextCursor"]
		if present && next != nil {
			if _, ok := next.(string); !ok {
				return nil, clientErrorf("Invalid %s cursor from server.", method)
			}
		}
		nextCursor, _ := next.(string)
		if strings.TrimSpace(nextCursor) == "" {
			return payloads, nil
		}
		cursor = nextCursor
	}
}

// matchesAny reports whether value matches a pattern, in which * matches
// anything, as Laravel's Str::is does.
func matchesAny(patterns []string, value string) bool {
	for _, pattern := range patterns {
		if pattern == value {
			return true
		}
		expression := "^" + strings.ReplaceAll(regexp.QuoteMeta(pattern), `\*`, ".*") + `\z`
		if matched, _ := regexp.MatchString("(?s)"+expression, value); matched {
			return true
		}
	}

	return false
}
