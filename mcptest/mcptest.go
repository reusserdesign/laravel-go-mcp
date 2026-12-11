// Package mcptest calls an MCP server's tools, resources, and prompts in
// tests, without a transport:
//
//	func TestTheWeatherToolReportsTheWeather(t *testing.T) {
//		client := tests.New(t)
//
//		mcptest.New(t, client.Context(), mcpservers.Weather()).
//			Tool(mcpservers.CurrentWeatherTool{}, map[string]any{"location": "New York City"}).
//			AssertOK().
//			AssertSee("New York City")
//	}
//
// Calls go through the server as a client's would, so a tool must be on the
// server, and its ShouldRegister applies.
package mcptest

import (
	"context"
	"encoding/json/v2"
	"math"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"go.laravel.com/auth"

	mcp "github.com/reusserdesign/laravel-go-mcp"
)

// Client calls one server as a test client of protocol version 2026-07-28.
type Client struct {
	t            testing.TB
	ctx          context.Context
	server       *mcp.Server
	capabilities map[string]any
}

// New returns a client for server. ctx must carry the application, such as
// a laraveltest client's Context(). New fails the test when the server
// couldn't serve, such as with two tools by one name.
func New(t testing.TB, ctx context.Context, server *mcp.Server) *Client {
	t.Helper()

	if err := server.Check(); err != nil {
		t.Fatal(err)
	}

	return &Client{t: t, ctx: ctx, server: server, capabilities: map[string]any{}}
}

// ActingAs returns a client that calls as user, whom Request.User returns.
func (c *Client) ActingAs[U auth.Authenticatable](user *U) *Client {
	clone := *c
	clone.ctx = auth.WithUser(c.ctx, user)

	return &clone
}

// WithClientCapabilities returns a client that declares capabilities, such
// as map[string]any{"elicitation": map[string]any{}}. Clients declare none by
// default.
func (c *Client) WithClientCapabilities(capabilities map[string]any) *Client {
	clone := *c
	clone.capabilities = capabilities

	return &clone
}

// Tool calls a tool on the server with arguments, which may be a map or a
// struct.
func (c *Client) Tool(tool mcp.Tool, arguments any) *Response {
	c.t.Helper()

	return c.ToolNamed(mcp.ToolName(tool), arguments)
}

// ToolNamed calls a tool by name.
func (c *Client) ToolNamed(name string, arguments any) *Response {
	c.t.Helper()

	res := c.Request("tools/call", map[string]any{"name": name, "arguments": orEmpty(arguments)})
	res.definition = c.Tools().Get(name)

	return res
}

// Prompt gets a prompt on the server with arguments.
func (c *Client) Prompt(prompt mcp.Prompt, arguments any) *Response {
	c.t.Helper()

	return c.PromptNamed(mcp.PromptName(prompt), arguments)
}

// PromptNamed gets a prompt by name.
func (c *Client) PromptNamed(name string, arguments any) *Response {
	c.t.Helper()

	res := c.Request("prompts/get", map[string]any{"name": name, "arguments": orEmpty(arguments)})
	res.definition = c.Prompts().Get(name)

	return res
}

// Resource reads a resource by URI.
func (c *Client) Resource(uri string) *Response {
	c.t.Helper()

	res := c.Request("resources/read", map[string]any{"uri": uri})
	res.definition = c.Resources().Get(uri)
	if res.definition == nil {
		for _, template := range c.list("resources/templates/list", "resourceTemplates") {
			text, _ := template["uriTemplate"].(string)
			if parsed, err := mcp.ParseURITemplate(text); err == nil {
				if _, ok := parsed.Match(uri); ok {
					res.definition = template
					break
				}
			}
		}
	}

	return res
}

// Tools lists every tool the server offers this caller, following
// pagination.
func (c *Client) Tools() *List {
	c.t.Helper()

	return &List{t: c.t, items: c.list("tools/list", "tools"), key: "name"}
}

// Prompts lists every prompt the server offers this caller.
func (c *Client) Prompts() *List {
	c.t.Helper()

	return &List{t: c.t, items: c.list("prompts/list", "prompts"), key: "name"}
}

// Resources lists every resource the server offers this caller, by URI.
func (c *Client) Resources() *List {
	c.t.Helper()

	return &List{t: c.t, items: c.list("resources/list", "resources"), key: "uri"}
}

// Skills lists every skill the server offers this caller, by URI.
func (c *Client) Skills() *List {
	c.t.Helper()

	return &List{t: c.t, items: c.list("skills/list", "skills"), key: "uri"}
}

// Skill gets a skill by the URI of its SKILL.md.
func (c *Client) Skill(uri string) *Response {
	c.t.Helper()

	res := c.Request("skills/get", map[string]any{"uri": uri})
	res.definition = c.Resources().Get(uri)

	return res
}

// Request sends any request, such as completion/complete. The request
// carries the stateless _meta, and a progress token so tools report
// progress.
func (c *Client) Request(method string, params map[string]any) *Response {
	c.t.Helper()

	sent := map[string]any{}
	for key, value := range params {
		sent[key] = value
	}
	meta := map[string]any{"progressToken": "test"}
	if given, ok := params["_meta"].(map[string]any); ok {
		for key, value := range given {
			meta[key] = value
		}
	}
	meta["io.modelcontextprotocol/protocolVersion"] = mcp.LatestProtocolVersion
	meta["io.modelcontextprotocol/clientCapabilities"] = c.capabilities
	meta["io.modelcontextprotocol/clientInfo"] = map[string]any{"name": "laravel-go-mcp-tests", "version": "1.0.0"}
	sent["_meta"] = meta

	encoded, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": sent})
	if err != nil {
		c.t.Fatalf("mcptest: encoding the %s request: %v", method, err)
	}

	var mu sync.Mutex
	var notifications []map[string]any
	answer := c.server.Serve(c.ctx, encoded, func(notification []byte) error {
		var decoded map[string]any
		if err := json.Unmarshal(notification, &decoded); err != nil {
			return err
		}
		mu.Lock()
		notifications = append(notifications, decoded)
		mu.Unlock()

		return nil
	})

	res := &Response{t: c.t, ctx: c.ctx, notifications: notifications}
	if err := json.Unmarshal(answer, &res.message); err != nil {
		c.t.Fatalf("mcptest: decoding the answer to %s: %v", method, err)
	}

	return res
}

func (c *Client) list(method, key string) []map[string]any {
	c.t.Helper()

	var items []map[string]any
	params := map[string]any{}
	for {
		result := c.Request(method, params).Result()
		listed, _ := result[key].([]any)
		for _, item := range listed {
			if definition, ok := item.(map[string]any); ok {
				items = append(items, definition)
			}
		}
		cursor, ok := result["nextCursor"].(string)
		if !ok {
			return items
		}
		params = map[string]any{"cursor": cursor}
	}
}

func orEmpty(arguments any) any {
	if arguments == nil {
		return map[string]any{}
	}

	return arguments
}

// Response is the answer to a test call, with the notifications it sent.
// Assertions report failures on the test and return the response.
type Response struct {
	t             testing.TB
	ctx           context.Context
	message       map[string]any
	notifications []map[string]any
	definition    map[string]any
}

// JSON is the whole JSON-RPC response.
func (r *Response) JSON() map[string]any {
	return r.message
}

// Result is the result, or nil for an error response.
func (r *Response) Result() map[string]any {
	result, _ := r.message["result"].(map[string]any)

	return result
}

// Error is the JSON-RPC error, or nil.
func (r *Response) Error() map[string]any {
	failure, _ := r.message["error"].(map[string]any)

	return failure
}

// Notifications are the notifications the call sent, such as progress.
func (r *Response) Notifications() []map[string]any {
	return r.notifications
}

// StructuredContent is the tool's structured content, or nil.
func (r *Response) StructuredContent() any {
	return r.Result()["structuredContent"]
}

// Text is every piece of text: tool content, prompt messages, resource
// contents, the text of embedded resources, and error messages, one per line.
func (r *Response) Text() string {
	result := r.Result()
	var texts []string

	var blocks []any
	for _, key := range []string{"content", "contents"} {
		items, _ := result[key].([]any)
		blocks = append(blocks, items...)
	}
	messages, _ := result["messages"].([]any)
	for _, m := range messages {
		if fields, ok := m.(map[string]any); ok {
			blocks = append(blocks, fields["content"])
		}
	}
	for _, block := range blocks {
		if fields, ok := block.(map[string]any); ok {
			if embedded, ok := fields["resource"].(map[string]any); ok {
				fields = embedded
			}
			if text, ok := fields["text"].(string); ok {
				texts = append(texts, text)
			}
		}
	}
	if message, ok := r.Error()["message"].(string); ok {
		texts = append(texts, message)
	}

	return strings.Join(texts, "\n")
}

func (r *Response) failed() bool {
	return r.Error() != nil || r.Result()["isError"] == true
}

// AssertOK asserts that the call succeeded: no JSON-RPC error, and no tool
// error.
func (r *Response) AssertOK() *Response {
	r.t.Helper()

	if r.failed() {
		r.t.Errorf("expected the MCP call to succeed, but it failed: %s", r.Text())
	}

	return r
}

// AssertHasErrors asserts that the call failed, with errors containing each
// of messages.
func (r *Response) AssertHasErrors(messages ...string) *Response {
	r.t.Helper()

	if !r.failed() {
		r.t.Errorf("expected the MCP call to fail, but it succeeded: %s", r.Text())
	}
	text := r.Text()
	for _, message := range messages {
		if !strings.Contains(text, message) {
			r.t.Errorf("expected the MCP errors to contain %q, but they were: %s", message, text)
		}
	}

	return r
}

// AssertSee asserts that the response's text or structured content contains
// text.
func (r *Response) AssertSee(text string) *Response {
	r.t.Helper()

	if seen := r.searchable(); !strings.Contains(seen, text) {
		r.t.Errorf("expected the MCP response to contain %q, but it was: %s", text, seen)
	}

	return r
}

// AssertDontSee asserts that the response's text and structured content
// don't contain text.
func (r *Response) AssertDontSee(text string) *Response {
	r.t.Helper()

	if seen := r.searchable(); strings.Contains(seen, text) {
		r.t.Errorf("expected the MCP response not to contain %q, but it was: %s", text, seen)
	}

	return r
}

func (r *Response) searchable() string {
	seen := r.Text()
	if structured := r.StructuredContent(); structured != nil {
		encoded, _ := json.Marshal(structured)
		seen += "\n" + string(encoded)
	}

	return seen
}

// AssertErrorCode asserts that the response is a JSON-RPC error with code.
func (r *Response) AssertErrorCode(code int) *Response {
	r.t.Helper()

	if actual, _ := r.Error()["code"].(float64); r.Error() == nil || int(actual) != code {
		r.t.Errorf("expected a JSON-RPC error with code %d, got: %v", code, r.message)
	}

	return r
}

// AssertExactStructuredContent asserts that the structured content equals
// expected exactly.
func (r *Response) AssertExactStructuredContent(expected any) *Response {
	r.t.Helper()

	if actual := r.StructuredContent(); !reflect.DeepEqual(actual, plain(expected)) {
		r.t.Errorf("the structured content differs: got %v, want %v", actual, plain(expected))
	}

	return r
}

// AssertStructuredContent asserts that the structured content contains
// expected: every key it names with the same values, allowing others, and
// each item of an array somewhere in the array.
func (r *Response) AssertStructuredContent(expected any) *Response {
	r.t.Helper()

	if actual := r.StructuredContent(); !contains(actual, plain(expected)) {
		r.t.Errorf("expected the structured content %v to contain %v", actual, plain(expected))
	}

	return r
}

// AssertStructuredContentPath asserts the value at a "dot" path of the
// structured content, such as days.0.day.
func (r *Response) AssertStructuredContentPath(path string, expected any) *Response {
	r.t.Helper()

	actual, found := at(r.StructuredContent(), path)
	if !found || !reflect.DeepEqual(actual, plain(expected)) {
		r.t.Errorf("the structured content at %q is %v, want %v", path, actual, plain(expected))
	}

	return r
}

// AssertStructuredContentMissingPath asserts that a "dot" path of the
// structured content doesn't exist.
func (r *Response) AssertStructuredContentMissingPath(path string) *Response {
	r.t.Helper()

	if actual, found := at(r.StructuredContent(), path); found {
		r.t.Errorf("expected no structured content at %q, found %v", path, actual)
	}

	return r
}

// AssertStructuredContentCount asserts how many items the structured
// content holds at path, or at its root when path is "".
func (r *Response) AssertStructuredContentCount(count int, path string) *Response {
	r.t.Helper()

	value, _ := at(r.StructuredContent(), path)
	actual := 0
	switch value := value.(type) {
	case []any:
		actual = len(value)
	case map[string]any:
		actual = len(value)
	}
	if actual != count {
		r.t.Errorf("the structured content at %q holds %d items, want %d", path, actual, count)
	}

	return r
}

// AssertSentNotification asserts that the call sent a method notification,
// with params containing params when it isn't nil.
func (r *Response) AssertSentNotification(method string, params any) *Response {
	r.t.Helper()

	for _, notification := range r.notifications {
		if notification["method"] == method && (params == nil || contains(notification["params"], plain(params))) {
			return r
		}
	}
	r.t.Errorf("expected a %q notification, got: %v", method, r.notifications)

	return r
}

// AssertNotificationCount asserts how many notifications the call sent.
func (r *Response) AssertNotificationCount(count int) *Response {
	r.t.Helper()

	if len(r.notifications) != count {
		r.t.Errorf("the call sent %d notifications, want %d: %v", len(r.notifications), count, r.notifications)
	}

	return r
}

// AssertSentProgress asserts that the call reported progress. Leave total at
// 0 and message empty to match any.
func (r *Response) AssertSentProgress(progress, total float64, message string) *Response {
	r.t.Helper()

	params := map[string]any{"progress": progress}
	if total != 0 {
		params["total"] = total
	}
	if message != "" {
		params["message"] = message
	}

	return r.AssertSentNotification("notifications/progress", params)
}

// AssertName asserts the name the tool, prompt, or resource is advertised
// under.
func (r *Response) AssertName(name string) *Response {
	r.t.Helper()

	return r.assertDefinition("name", name)
}

// AssertTitle asserts the title the tool, prompt, or resource is advertised
// with.
func (r *Response) AssertTitle(title string) *Response {
	r.t.Helper()

	return r.assertDefinition("title", title)
}

// AssertDescription asserts the description the tool, prompt, or resource is
// advertised with.
func (r *Response) AssertDescription(description string) *Response {
	r.t.Helper()

	return r.assertDefinition("description", description)
}

func (r *Response) assertDefinition(field, expected string) *Response {
	r.t.Helper()

	if r.definition == nil {
		r.t.Errorf("the server doesn't offer this primitive to this caller")
		return r
	}
	if actual := r.definition[field]; actual != expected {
		r.t.Errorf("the %s is %v, want %q", field, actual, expected)
	}

	return r
}

// List is a listing of the tools, prompts, or resources a server offers.
type List struct {
	t     testing.TB
	items []map[string]any
	key   string
}

// Items are the definitions, as clients see them.
func (l *List) Items() []map[string]any {
	return l.items
}

// Names are the names, or URIs for resources, in order.
func (l *List) Names() []string {
	var names []string
	for _, item := range l.items {
		if name, ok := item[l.key].(string); ok {
			names = append(names, name)
		}
	}

	return names
}

// Get is the definition named name, or nil.
func (l *List) Get(name string) map[string]any {
	for _, item := range l.items {
		if item[l.key] == name {
			return item
		}
	}

	return nil
}

func (l *List) AssertRegistered(name string) *List {
	l.t.Helper()

	if l.Get(name) == nil {
		l.t.Errorf("expected %q to be offered, got: %v", name, l.Names())
	}

	return l
}

func (l *List) AssertNotRegistered(name string) *List {
	l.t.Helper()

	if l.Get(name) != nil {
		l.t.Errorf("expected %q not to be offered", name)
	}

	return l
}

func (l *List) AssertCount(count int) *List {
	l.t.Helper()

	if len(l.items) != count {
		l.t.Errorf("the listing holds %d items, want %d: %v", len(l.items), count, l.Names())
	}

	return l
}

// plain is value as JSON decodes it, so expectations written with ints and
// structs compare with decoded responses.
func plain(value any) any {
	encoded, err := json.Marshal(value)
	if err != nil {
		return value
	}
	var decoded any
	if json.Unmarshal(encoded, &decoded) != nil {
		return value
	}

	return decoded
}

// contains reports whether actual contains expected: equal scalars, objects
// with every expected key, and arrays with each expected item somewhere.
func contains(actual, expected any) bool {
	switch expected := expected.(type) {
	case map[string]any:
		fields, ok := actual.(map[string]any)
		if !ok {
			return false
		}
		for key, value := range expected {
			if got, present := fields[key]; !present || !contains(got, value) {
				return false
			}
		}
		return true
	case []any:
		items, ok := actual.([]any)
		if !ok {
			return false
		}
		for _, want := range expected {
			found := false
			for _, item := range items {
				if contains(item, want) {
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
		return true
	case float64:
		number, ok := actual.(float64)
		return ok && math.Abs(number-expected) < 1e-9
	}

	return reflect.DeepEqual(actual, expected)
}

// at is the value at a "dot" path, or the value itself for "".
func at(value any, path string) (any, bool) {
	if path == "" {
		return value, value != nil
	}
	for segment := range strings.SplitSeq(path, ".") {
		switch current := value.(type) {
		case map[string]any:
			next, ok := current[segment]
			if !ok {
				return nil, false
			}
			value = next
		case []any:
			index, err := strconv.Atoi(segment)
			if err != nil || index < 0 || index >= len(current) {
				return nil, false
			}
			value = current[index]
		default:
			return nil, false
		}
	}

	return value, true
}
