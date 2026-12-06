package mcp

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"unicode"

	"go.laravel.com/web"
)

// ToolSearch puts a catalog of tools behind two tools, search_tools and
// execute_tools, so a server with many tools doesn't fill the model's
// context with every definition. The model searches the catalog for what it
// needs, then executes those tools by name:
//
//	catalog := mcp.ToolSearch{Catalog: []mcp.Tool{CreateInvoiceTool{}, RefundOrderTool{}, ...}}
//
//	return &mcp.Server{
//		Name:  "Billing",
//		Tools: append([]mcp.Tool{CurrentUserTool{}}, catalog.Tools()...),
//	}
//
// Catalog tools keep their ShouldRegister methods, and the server's
// AuthorizeTool checks every call execute_tools makes.
type ToolSearch struct {
	// Catalog is the tools to search and execute.
	Catalog []Tool
	// MaxToolCalls caps the calls one execute_tools makes. It defaults to
	// 10.
	MaxToolCalls int
	// MaxOutputBytes caps the JSON either tool answers with. It defaults to
	// 65,536 bytes, and is at least 256.
	MaxOutputBytes int
}

// Tools are the search_tools and execute_tools tools over the catalog.
func (s ToolSearch) Tools() []Tool {
	catalog := &s

	return []Tool{searchTools{catalog}, executeTools{catalog}}
}

func (s *ToolSearch) maxToolCalls() int {
	if s.MaxToolCalls < 1 {
		return 10
	}

	return s.MaxToolCalls
}

func (s *ToolSearch) maxOutputBytes() int {
	if s.MaxOutputBytes == 0 {
		return 65_536
	}

	return max(256, s.MaxOutputBytes)
}

// check reports two catalog tools with one name.
func (s *ToolSearch) check() error {
	names := map[string]bool{}
	for _, tool := range s.Catalog {
		name := ToolName(tool)
		if names[name] {
			return fmt.Errorf("duplicate tool name [%s] in the ToolSearch catalog", name)
		}
		names[name] = true
	}

	return nil
}

func (s *ToolSearch) tool(name string) (Tool, bool) {
	for _, tool := range s.Catalog {
		if ToolName(tool) == name {
			return tool, true
		}
	}

	return nil, false
}

// searchTerms are the lowercase words and numbers of text.
func searchTerms(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	})
}

// search ranks the catalog tools offered to the caller of r: a name made of
// exactly the query's terms first, then by where each term appears, in the
// name, the description, or the schema.
func (s *ToolSearch) search(r *Request, query string, limit int) message {
	terms := searchTerms(query)

	type candidate struct {
		score int
		tool  message
	}
	var candidates []candidate
	for _, tool := range s.Catalog {
		if !offered(tool, r) {
			continue
		}
		name := strings.ToLower(ToolName(tool))
		description := strings.ToLower(tool.Description())
		schema := toolSchema(tool).inputSchema()
		schemaText := strings.ToLower(string(encode(schema)))

		score := 0
		if len(terms) > 0 && slices.Equal(terms, searchTerms(name)) {
			score = 8
		}
		for _, term := range terms {
			if strings.Contains(name, term) {
				score += 4
			}
			if strings.Contains(description, term) {
				score += 2
			}
			if strings.Contains(schemaText, term) {
				score++
			}
		}
		if len(terms) > 0 && score == 0 {
			continue
		}

		definition := message{"name": ToolName(tool), "description": tool.Description(), "inputSchema": schema}
		if annotations := toolAnnotations(tool).message(""); len(annotations) > 1 {
			delete(annotations, "title")
			definition["annotations"] = annotations
		}
		candidates = append(candidates, candidate{score: score, tool: definition})
	}
	slices.SortStableFunc(candidates, func(a, b candidate) int { return b.score - a.score })

	tools := []message{}
	hasMore := len(candidates) > limit
	size := len(encode(message{"ok": true, "tools": []message{}, "hasMore": false}))
	for _, each := range candidates[:min(limit, len(candidates))] {
		size += len(encode(each.tool)) + 1
		if size > s.maxOutputBytes() {
			if len(tools) == 0 {
				return s.outputLimitExceeded(0, 0)
			}
			hasMore = true
			break
		}
		tools = append(tools, each.tool)
	}

	return message{"ok": true, "tools": tools, "hasMore": hasMore}
}

// execute runs each call in order, stopping at the first that fails.
func (s *ToolSearch) execute(r *Request, calls []map[string]any) message {
	results := []message{}
	size := len(encode(message{"ok": true, "results": []message{}}))

	meta := maps.Clone(r.meta)
	delete(meta, "progressToken")

	for index, call := range calls {
		name, _ := call["name"].(string)
		arguments, _ := call["arguments"].(map[string]any)
		if arguments == nil {
			arguments = map[string]any{}
		}

		inner := NewRequest(r.Context, arguments)
		inner.meta, inner.http, inner.notify, inner.server = meta, r.http, r.notify, r.server

		var result message
		tool, found := s.tool(name)
		switch {
		case !found:
			result = failedToolResult(fmt.Sprintf("Tool [%s] was not found in the catalog.", name))
		case !offered(tool, inner):
			result = failedToolResult(fmt.Sprintf("Tool [%s] is not available.", name))
		case r.server != nil:
			result = toolResult(r, r.server.invoke(tool, inner), false)
		default:
			result = toolResult(r, (&Server{}).invoke(tool, inner), false)
		}

		entry := maps.Clone(result)
		entry["name"] = name
		results = append(results, entry)
		size += len(encode(entry)) + 1
		if size > s.maxOutputBytes() {
			return s.outputLimitExceeded(len(results), index+1)
		}
		if result["isError"] == true {
			return message{"ok": false, "results": results}
		}
	}

	return message{"ok": true, "results": results}
}

func (s *ToolSearch) outputLimitExceeded(completed, attempted int) message {
	return message{
		"ok": false,
		"error": message{
			"kind":    "OutputLimitExceeded",
			"message": fmt.Sprintf("The tool output exceeded %d bytes.", s.maxOutputBytes()),
		},
		"completedToolCalls": completed,
		"attemptedToolCalls": attempted,
	}
}

func failedToolResult(text string) message {
	return message{"content": []message{{"type": "text", "text": text}}, "isError": true}
}

// searchResponse is the JSON a catalog tool answers with, as an error when
// it isn't ok.
func searchResponse(result message) *Response {
	text := string(encode(result))
	if result["ok"] != true {
		return Error(text)
	}

	return Text(text)
}

type searchTools struct{ catalog *ToolSearch }

func (searchTools) Name() string  { return "search_tools" }
func (searchTools) Title() string { return "Search Tools" }

func (searchTools) Description() string {
	return "Search the tools available through execute_tools. Returns exact tool names, descriptions, and complete input schemas. An empty query browses the catalog."
}

func (searchTools) Annotations() ToolAnnotations { return ToolAnnotations{ReadOnly: true} }

func (searchTools) Schema() Schema {
	return Schema{
		"type": "object",
		"properties": map[string]any{
			"query": map[string]any{"type": "string", "maxLength": 4096, "description": "Search terms. An empty query browses the catalog."},
			"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 50, "description": "Maximum results to return. Defaults to 10."},
		},
	}
}

func (t searchTools) check() error { return t.catalog.check() }

func (t searchTools) Handle(r *Request) (*Response, error) {
	query, limit := "", 10
	switch value := r.Get("query").(type) {
	case nil:
	case string:
		if len([]rune(value)) > 4096 {
			return nil, invalid("The query field must not be greater than 4096 characters.")
		}
		query = value
	default:
		return nil, invalid("The query field must be a string.")
	}
	switch value := r.Get("limit").(type) {
	case nil:
	case float64:
		if value != float64(int(value)) || value < 1 || value > 50 {
			return nil, invalid("The limit field must be between 1 and 50.")
		}
		limit = int(value)
	default:
		return nil, invalid("The limit field must be an integer.")
	}

	return searchResponse(t.catalog.search(r, query, limit)), nil
}

type executeTools struct{ catalog *ToolSearch }

func (executeTools) Name() string  { return "execute_tools" }
func (executeTools) Title() string { return "Execute Tools" }

func (executeTools) Description() string {
	return `Execute one or more independent catalog tools synchronously in order. Pass {"calls":[{"name":"tool_name","arguments":{"key":"value"}}]} using exact names and arguments returned by search_tools. Execution stops on the first error. If a call depends on a previous result, invoke execute_tools again with a new calls array.`
}

func (executeTools) Annotations() ToolAnnotations { return ToolAnnotations{OpenWorld: new(true)} }

func (t executeTools) Schema() Schema {
	return Schema{
		"type": "object",
		"properties": map[string]any{
			"calls": map[string]any{
				"type":        "array",
				"description": "Independent tool calls to execute synchronously in order.",
				"minItems":    1,
				"maxItems":    t.catalog.maxToolCalls(),
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"name":      map[string]any{"type": "string", "maxLength": 255, "description": "The exact tool name returned by search_tools."},
						"arguments": map[string]any{"type": "object", "description": "Arguments matching the tool input schema."},
					},
					"required":             []string{"name"},
					"additionalProperties": false,
				},
			},
		},
		"required": []string{"calls"},
	}
}

func (t executeTools) Handle(r *Request) (*Response, error) {
	listed, ok := r.Get("calls").([]any)
	switch {
	case r.Get("calls") == nil:
		return nil, invalid("The calls field is required.")
	case !ok:
		return nil, invalid("The calls field must be a list.")
	case len(listed) < 1:
		return nil, invalid("The calls field must have at least 1 items.")
	case len(listed) > t.catalog.maxToolCalls():
		return nil, invalid(fmt.Sprintf("The calls field must not have more than %d items.", t.catalog.maxToolCalls()))
	}

	calls := make([]map[string]any, len(listed))
	for index, item := range listed {
		call, ok := item.(map[string]any)
		if !ok {
			return nil, invalid(fmt.Sprintf("The calls.%d field must be an object.", index))
		}
		for key := range call {
			if key != "name" && key != "arguments" {
				return nil, invalid(fmt.Sprintf("The calls.%d field may only have name and arguments.", index))
			}
		}
		name, ok := call["name"].(string)
		switch {
		case call["name"] == nil:
			return nil, invalid(fmt.Sprintf("The calls.%d.name field is required.", index))
		case !ok:
			return nil, invalid(fmt.Sprintf("The calls.%d.name field must be a string.", index))
		case len([]rune(name)) > 255:
			return nil, invalid(fmt.Sprintf("The calls.%d.name field must not be greater than 255 characters.", index))
		}
		if arguments, present := call["arguments"]; present && arguments != nil {
			if _, ok := arguments.(map[string]any); !ok {
				return nil, invalid(fmt.Sprintf("The calls.%d.arguments field must be an object.", index))
			}
		}
		calls[index] = call
	}

	return searchResponse(t.catalog.execute(r, calls)), nil
}

// invalid is an error the model sees, for arguments that don't fit.
func invalid(text string) error {
	return web.Errorf(http.StatusUnprocessableEntity, "%s", text)
}
