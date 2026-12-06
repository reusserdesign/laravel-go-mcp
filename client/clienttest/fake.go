package clienttest

import (
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"

	mcp "github.com/reusserdesign/laravel-go-mcp"
	"github.com/reusserdesign/laravel-go-mcp/client"
)

// Fake is a scripted MCP server for tests of code that uses a client:
// register what it lists and how it answers, then get a client of it. It
// records every request like a [Transport], so its assertions apply too.
//
//	fake := clienttest.NewFake(t).
//		Tool("current-weather", func(arguments map[string]any) any {
//			return "Sunny in " + arguments["location"].(string) + "."
//		}).
//		Resource("weather://guidelines", "# Guidelines")
//
//	c := fake.Client()
type Fake struct {
	*Transport

	mu           sync.Mutex
	name         string
	instructions string
	legacy       bool
	tools        []fakeTool
	prompts      []fakePrompt
	resources    []fakeResource
	templates    []map[string]any
	responses    map[string]any
	failures     map[string]*mcp.RPCError
}

type fakeTool struct {
	definition map[string]any
	result     any
}

type fakePrompt struct {
	definition map[string]any
	result     any
}

type fakeResource struct {
	definition map[string]any
	contents   any
}

// NewFake returns a fake server with nothing registered, speaking protocol
// version 2026-07-28.
func NewFake(t testing.TB) *Fake {
	f := &Fake{name: "Fake MCP Server", responses: map[string]any{}, failures: map[string]*mcp.RPCError{}}
	f.Transport = NewTransport(t, context.Background(), f.serve)

	return f
}

// Named sets the server's name and instructions.
func (f *Fake) Named(name, instructions string) *Fake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.name, f.instructions = name, instructions

	return f
}

// Legacy makes the fake a server of protocol version 2025-11-25, which
// doesn't know server/discover and connects through initialize.
func (f *Fake) Legacy() *Fake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.legacy = true

	return f
}

// Tool registers a tool named name, which answers calls with result:
//
//   - a string, as text content;
//   - an error, as a tool error with its message;
//   - a *client.ToolResult, as it is;
//   - a map[string]any, as the raw tools/call result;
//   - a func(arguments map[string]any) any, whose return value is one of
//     these, for each call;
//   - anything else, as text content of its JSON.
func (f *Fake) Tool(name string, result any) *Fake {
	return f.ToolWith(map[string]any{"name": name, "inputSchema": map[string]any{"type": "object"}}, result)
}

// ToolWith registers a tool by its full definition, as tools/list lists it,
// such as with an input schema that mirrors arguments into headers.
func (f *Fake) ToolWith(definition map[string]any, result any) *Fake {
	f.mu.Lock()
	defer f.mu.Unlock()

	definition = maps.Clone(definition)
	if _, ok := definition["inputSchema"]; !ok {
		definition["inputSchema"] = map[string]any{"type": "object"}
	}
	name, _ := definition["name"].(string)
	f.tools = slices.DeleteFunc(f.tools, func(tool fakeTool) bool { return tool.definition["name"] == name })
	f.tools = append(f.tools, fakeTool{definition: definition, result: result})

	return f
}

// Prompt registers a prompt named name, which answers with result: a string
// as a user message, a *client.PromptResult, a map[string]any as the raw
// prompts/get result, or a func(arguments map[string]any) any returning one
// of these.
func (f *Fake) Prompt(name string, result any) *Fake {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.prompts = slices.DeleteFunc(f.prompts, func(prompt fakePrompt) bool { return prompt.definition["name"] == name })
	f.prompts = append(f.prompts, fakePrompt{definition: map[string]any{"name": name}, result: result})

	return f
}

// Resource registers a resource at uri, whose contents are a string as
// text, a []byte as a blob, a map[string]any as the raw resources/read
// result, or a func(uri string) any returning one of these.
func (f *Fake) Resource(uri string, contents any) *Fake {
	f.mu.Lock()
	defer f.mu.Unlock()

	definition := map[string]any{"uri": uri, "name": uri}
	if _, ok := contents.([]byte); ok {
		definition["mimeType"] = "application/octet-stream"
	} else {
		definition["mimeType"] = "text/plain"
	}
	f.resources = slices.DeleteFunc(f.resources, func(resource fakeResource) bool { return resource.definition["uri"] == uri })
	f.resources = append(f.resources, fakeResource{definition: definition, contents: contents})

	return f
}

// ResourceTemplate lists a resource template, by its full definition.
func (f *Fake) ResourceTemplate(definition map[string]any) *Fake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.templates = append(f.templates, maps.Clone(definition))

	return f
}

// Respond answers every request with method with result, in place of what
// the fake would answer.
func (f *Fake) Respond(method string, result map[string]any) *Fake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.responses[method] = maps.Clone(result)
	delete(f.failures, method)

	return f
}

// Fail answers every request with method with err.
func (f *Fake) Fail(method string, err *mcp.RPCError) *Fake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failures[method] = err
	delete(f.responses, method)

	return f
}

// Client returns a client of the fake.
func (f *Fake) Client(options ...client.Option) *client.Client {
	return client.New(f.Transport, options...)
}

func (f *Fake) serve(_ context.Context, message []byte, _ func([]byte) error) []byte {
	var frame map[string]any
	if err := json.Unmarshal(message, &frame); err != nil {
		return encode(map[string]any{"jsonrpc": "2.0", "error": map[string]any{"code": mcp.CodeParseError, "message": "Parse error"}})
	}
	id, hasID := frame["id"]
	if !hasID || id == nil {
		return nil
	}
	method, _ := frame["method"].(string)
	params, _ := frame["params"].(map[string]any)

	result, failure := f.answer(method, params)
	if failure != nil {
		body := map[string]any{"code": failure.Code, "message": failure.Message}
		if failure.Data != nil {
			body["data"] = failure.Data
		}
		return encode(map[string]any{"jsonrpc": "2.0", "id": id, "error": body})
	}
	if _, ok := result["resultType"]; !ok {
		result["resultType"] = "complete"
	}

	return encode(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func (f *Fake) answer(method string, params map[string]any) (map[string]any, *mcp.RPCError) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if failure, ok := f.failures[method]; ok {
		return nil, failure
	}
	if response, ok := f.responses[method]; ok {
		return maps.Clone(response.(map[string]any)), nil
	}

	capabilities := map[string]any{"tools": map[string]any{}, "prompts": map[string]any{}, "resources": map[string]any{}}
	info := map[string]any{"name": f.name, "version": "1.0.0"}

	switch method {
	case "server/discover":
		if f.legacy {
			return nil, &mcp.RPCError{Code: mcp.CodeMethodNotFound, Message: "Method not found"}
		}
		result := map[string]any{
			"supportedVersions": mcp.ModernProtocolVersions,
			"capabilities":      capabilities,
			"_meta":             map[string]any{"io.modelcontextprotocol/serverInfo": info},
		}
		if f.instructions != "" {
			result["instructions"] = f.instructions
		}
		return result, nil
	case "initialize":
		version, _ := params["protocolVersion"].(string)
		if !slices.Contains(mcp.LegacyProtocolVersions, version) {
			version = mcp.LegacyProtocolVersions[0]
		}
		result := map[string]any{"protocolVersion": version, "capabilities": capabilities, "serverInfo": info}
		if f.instructions != "" {
			result["instructions"] = f.instructions
		}
		return result, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		tools := []any{}
		for _, tool := range f.tools {
			tools = append(tools, tool.definition)
		}
		return map[string]any{"tools": tools}, nil
	case "tools/call":
		name, _ := params["name"].(string)
		arguments, _ := params["arguments"].(map[string]any)
		for _, tool := range f.tools {
			if tool.definition["name"] == name {
				return toolResult(tool.result, arguments), nil
			}
		}
		return nil, &mcp.RPCError{Code: mcp.CodeInvalidParams, Message: fmt.Sprintf("Tool [%s] not found.", name)}
	case "prompts/list":
		prompts := []any{}
		for _, prompt := range f.prompts {
			prompts = append(prompts, prompt.definition)
		}
		return map[string]any{"prompts": prompts}, nil
	case "prompts/get":
		name, _ := params["name"].(string)
		arguments, _ := params["arguments"].(map[string]any)
		for _, prompt := range f.prompts {
			if prompt.definition["name"] == name {
				return promptResult(prompt.result, arguments), nil
			}
		}
		return nil, &mcp.RPCError{Code: mcp.CodeInvalidParams, Message: fmt.Sprintf("Prompt [%s] not found.", name)}
	case "resources/list":
		resources := []any{}
		for _, resource := range f.resources {
			resources = append(resources, resource.definition)
		}
		return map[string]any{"resources": resources}, nil
	case "resources/templates/list":
		templates := []any{}
		for _, template := range f.templates {
			templates = append(templates, template)
		}
		return map[string]any{"resourceTemplates": templates}, nil
	case "resources/read":
		uri, _ := params["uri"].(string)
		for _, resource := range f.resources {
			if resource.definition["uri"] == uri {
				return resourceResult(uri, resource.definition["mimeType"], resource.contents), nil
			}
		}
		return nil, &mcp.RPCError{Code: -32002, Message: fmt.Sprintf("Resource [%s] not found.", uri)}
	}

	return nil, &mcp.RPCError{Code: mcp.CodeMethodNotFound, Message: fmt.Sprintf("The method [%s] was not found.", method)}
}

func toolResult(result any, arguments map[string]any) map[string]any {
	if handle, ok := result.(func(map[string]any) any); ok {
		result = handle(arguments)
	}

	switch result := result.(type) {
	case nil:
		return map[string]any{"content": []any{}, "isError": false}
	case string:
		return map[string]any{"content": []any{text(result)}, "isError": false}
	case error:
		return map[string]any{"content": []any{text(result.Error())}, "isError": true}
	case *client.ToolResult:
		converted := map[string]any{"content": result.Content, "isError": result.IsError}
		if result.StructuredContent != nil {
			converted["structuredContent"] = result.StructuredContent
		}
		if result.Meta != nil {
			converted["_meta"] = result.Meta
		}
		return converted
	case map[string]any:
		return maps.Clone(result)
	}

	encoded, _ := json.Marshal(result)

	return map[string]any{"content": []any{text(string(encoded))}, "isError": false}
}

func promptResult(result any, arguments map[string]any) map[string]any {
	if handle, ok := result.(func(map[string]any) any); ok {
		result = handle(arguments)
	}

	switch result := result.(type) {
	case string:
		return map[string]any{"messages": []any{map[string]any{"role": "user", "content": text(result)}}}
	case *client.PromptResult:
		converted := map[string]any{"messages": result.Messages}
		if result.Description != "" {
			converted["description"] = result.Description
		}
		return converted
	case map[string]any:
		return maps.Clone(result)
	}

	return map[string]any{"messages": []any{}}
}

func resourceResult(uri string, mimeType, contents any) map[string]any {
	if handle, ok := contents.(func(string) any); ok {
		contents = handle(uri)
	}

	switch contents := contents.(type) {
	case string:
		return map[string]any{"contents": []any{map[string]any{"uri": uri, "mimeType": mimeType, "text": contents}}}
	case []byte:
		return map[string]any{"contents": []any{map[string]any{"uri": uri, "mimeType": mimeType, "blob": base64.StdEncoding.EncodeToString(contents)}}}
	case map[string]any:
		return maps.Clone(contents)
	}

	return map[string]any{"contents": []any{}}
}

func text(value string) map[string]any {
	return map[string]any{"type": "text", "text": value}
}

func encode(value any) []byte {
	encoded, _ := json.Marshal(value)

	return encoded
}
