package client

import (
	"context"
	"maps"
	"slices"
	"strings"

	mcp "github.com/reusserdesign/laravel-go-mcp"
)

// Tool is a tool a server lists. Call calls it through the client that
// listed it, with the Mcp-Param-* headers its input schema mirrors.
type Tool struct {
	Name         string
	Title        string
	Description  string
	InputSchema  map[string]any
	OutputSchema map[string]any
	Annotations  map[string]any
	Meta         map[string]any

	client   *Client
	mirrored []mcp.MirroredParameter
}

// NewTool returns a tool from its definition, as tools/list lists it, bound
// to client so Call reaches it. client may be nil for a tool that's only
// described. It fails when the definition is malformed, or its input schema
// mirrors arguments into headers that can't be sent.
func NewTool(client *Client, definition map[string]any) (*Tool, error) {
	name, _ := definition["name"].(string)
	title, ok1 := optionalString(definition, "title")
	description, ok2 := optionalString(definition, "description")
	input, ok3 := optionalObject(definition, "inputSchema")
	output, ok4 := optionalObject(definition, "outputSchema")
	annotations, ok5 := optionalObject(definition, "annotations")
	meta, ok6 := optionalObject(definition, "_meta")
	if name == "" || !ok1 || !ok2 || !ok3 || !ok4 || !ok5 || !ok6 {
		return nil, clientErrorf("Invalid tool payload from server.")
	}
	if input == nil {
		input = map[string]any{}
	}
	if annotations == nil {
		annotations = map[string]any{}
	}

	mirrored, err := mcp.MirroredParameters(input)
	if err != nil {
		return nil, &mirrorError{err: err}
	}

	return &Tool{
		Name:         name,
		Title:        title,
		Description:  description,
		InputSchema:  input,
		OutputSchema: output,
		Annotations:  annotations,
		Meta:         meta,
		client:       client,
		mirrored:     mirrored,
	}, nil
}

// mirrorError is a tool whose schema can't be mirrored into headers.
type mirrorError struct{ err error }

func (e *mirrorError) Error() string { return e.err.Error() }

func (e *mirrorError) As(target any) bool {
	return asClientError(target, e.err.Error(), e.err)
}

// MirroredParameters are the arguments the tool's input schema mirrors into
// Mcp-Param-* headers.
func (t *Tool) MirroredParameters() []mcp.MirroredParameter {
	return slices.Clone(t.mirrored)
}

// MirroredHeaders are the Mcp-Param-* headers a call with arguments sends.
// It fails when an argument isn't of the type its header carries.
func (t *Tool) MirroredHeaders(arguments map[string]any) (map[string]string, error) {
	return mirroredHeaders(t.mirrored, arguments)
}

// Call calls the tool with arguments through the client that listed it.
func (t *Tool) Call(ctx context.Context, arguments map[string]any) (*ToolResult, error) {
	if t.client == nil {
		return nil, clientErrorf("Tool [%s] is not bound to a client.", t.Name)
	}

	return t.client.callTool(ctx, t.Name, arguments, t)
}

func mirroredHeaders(parameters []mcp.MirroredParameter, arguments map[string]any) (map[string]string, error) {
	headers := map[string]string{}
	for _, parameter := range parameters {
		value, present := parameter.Value(arguments)
		if !present {
			continue
		}
		text, ok := parameter.Stringify(value)
		if !ok {
			return nil, clientErrorf("The [/%s] argument cannot be mirrored into the [%s] header as a [%s].", strings.Join(parameter.Path, "/"), parameter.Header(), parameter.Type)
		}
		headers[parameter.Header()] = mcp.EncodeHeaderValue(text)
	}

	return headers, nil
}

// Prompt is a prompt a server lists.
type Prompt struct {
	Name        string
	Title       string
	Description string
	// Arguments are the prompt's arguments, each with a name, and maybe a
	// description and whether it's required.
	Arguments []map[string]any
	Meta      map[string]any
}

func promptFrom(payload map[string]any) (*Prompt, error) {
	name, _ := payload["name"].(string)
	title, ok1 := optionalString(payload, "title")
	description, ok2 := optionalString(payload, "description")
	arguments, ok3 := listOr(payload, "arguments")
	meta, ok4 := optionalObject(payload, "_meta")
	if name == "" || !ok1 || !ok2 || !ok3 || !ok4 {
		return nil, clientErrorf("Invalid prompt payload from server.")
	}

	return &Prompt{Name: name, Title: title, Description: description, Arguments: objects(arguments), Meta: meta}, nil
}

// Resource is a resource a server lists.
type Resource struct {
	URI         string
	Name        string
	Title       string
	Description string
	MimeType    string
	// Size is the size in bytes, or -1 when the server didn't say.
	Size        int64
	Annotations map[string]any
	Meta        map[string]any
}

func resourceFrom(payload map[string]any) (*Resource, error) {
	uri, _ := payload["uri"].(string)
	name, _ := payload["name"].(string)
	title, ok1 := optionalString(payload, "title")
	description, ok2 := optionalString(payload, "description")
	mimeType, ok3 := optionalString(payload, "mimeType")
	annotations, ok4 := optionalObject(payload, "annotations")
	meta, ok5 := optionalObject(payload, "_meta")
	size, ok6 := optionalSize(payload)
	if uri == "" || name == "" || !ok1 || !ok2 || !ok3 || !ok4 || !ok5 || !ok6 {
		return nil, clientErrorf("Invalid resource payload from server.")
	}
	if annotations == nil {
		annotations = map[string]any{}
	}

	return &Resource{URI: uri, Name: name, Title: title, Description: description, MimeType: mimeType, Size: size, Annotations: annotations, Meta: meta}, nil
}

func optionalSize(payload map[string]any) (int64, bool) {
	value, present := payload["size"]
	if !present || value == nil {
		return -1, true
	}
	number, ok := value.(float64)
	if !ok || number != float64(int64(number)) {
		return 0, false
	}

	return int64(number), true
}

// ResourceTemplate is a family of resources a server lists by URI template,
// such as weather://cities/{city}.
type ResourceTemplate struct {
	URITemplate string
	Name        string
	Title       string
	Description string
	MimeType    string
	Annotations map[string]any
	Meta        map[string]any
}

func resourceTemplateFrom(payload map[string]any) (*ResourceTemplate, error) {
	template, _ := payload["uriTemplate"].(string)
	name, _ := payload["name"].(string)
	title, ok1 := optionalString(payload, "title")
	description, ok2 := optionalString(payload, "description")
	mimeType, ok3 := optionalString(payload, "mimeType")
	annotations, ok4 := optionalObject(payload, "annotations")
	meta, ok5 := optionalObject(payload, "_meta")
	if template == "" || name == "" || !ok1 || !ok2 || !ok3 || !ok4 || !ok5 {
		return nil, clientErrorf("Invalid resource template payload from server.")
	}
	if annotations == nil {
		annotations = map[string]any{}
	}

	return &ResourceTemplate{URITemplate: template, Name: name, Title: title, Description: description, MimeType: mimeType, Annotations: annotations, Meta: meta}, nil
}

// Definition is the tool as tools/list lists it.
func (t *Tool) Definition() map[string]any {
	definition := map[string]any{"name": t.Name, "inputSchema": t.InputSchema}
	if t.Title != "" {
		definition["title"] = t.Title
	}
	if t.Description != "" {
		definition["description"] = t.Description
	}
	if t.OutputSchema != nil {
		definition["outputSchema"] = t.OutputSchema
	}
	if len(t.Annotations) > 0 {
		definition["annotations"] = maps.Clone(t.Annotations)
	}
	if t.Meta != nil {
		definition["_meta"] = t.Meta
	}

	return definition
}
