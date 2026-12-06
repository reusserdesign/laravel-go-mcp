package mcp

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
)

// Response is what a tool, resource, or prompt returns: one or more pieces of
// content, and optionally structured content and result metadata.
//
//	mcp.Text("Sunny, 72°F")
//	mcp.Text("Sunny, 72°F").And(mcp.Text("**Forecast**\n- Morning: 65°F"))
//	mcp.Structured(map[string]any{"temperature": 22.5, "conditions": "Sunny"})
//	mcp.Text("It's 22.5°C and sunny.").WithStructuredContent(map[string]any{"temperature": 22.5})
//	mcp.Many(
//		mcp.TextContent("You are a weather assistant.").AsAssistant(),
//		mcp.TextContent("What's the weather in Tokyo?"),
//	)
type Response struct {
	content    []Content
	structured any
	meta       map[string]any
	isError    bool
}

func Text(text string) *Response {
	return Many(TextContent(text))
}

// Error is an error the client and the model should see, such as a refusal
// or a record that doesn't exist. Tools report it as a result with isError,
// so the model can correct itself; resources and prompts report it as a
// JSON-RPC error. Name the tool or argument that fixes the problem, since
// the model acts on the message.
func Error(message string) *Response {
	res := Text(message)
	res.isError = true

	return res
}

// JSON is value as indented JSON text.
func JSON(value any) *Response {
	encoded, err := json.Marshal(value, json.Deterministic(true), jsontext.WithIndent("  "))
	if err != nil {
		return Text(err.Error())
	}

	return Text(string(encoded))
}

// Structured is structured content, for a tool with an output schema, along
// with the same JSON as text for clients that only read text.
func Structured(value any) *Response {
	plain := plainJSON(value)
	res := JSON(plain).WithStructuredContent(plain)
	res.content[0].mirrorsStructured = true

	return res
}

func Image(data []byte, mimeType string) *Response {
	return Many(ImageContent(data, mimeType))
}

func Audio(data []byte, mimeType string) *Response {
	return Many(AudioContent(data, mimeType))
}

// Blob is binary contents, for a resource.
func Blob(data []byte) *Response {
	return Many(BlobContent(data))
}

func Link(link ResourceLink) *Response {
	return Many(LinkContent(link))
}

// Many is a response of several pieces of content.
func Many(content ...Content) *Response {
	return &Response{content: content}
}

// And appends other's content. The response is an error if either is.
func (r *Response) And(other *Response) *Response {
	r.content = append(r.content, other.content...)
	r.isError = r.isError || other.isError
	if other.structured != nil {
		r.structured = other.structured
	}
	for key, value := range other.meta {
		r.meta = withEntry(r.meta, key, value)
	}

	return r
}

// WithStructuredContent sets the structured content: any JSON value matching
// the tool's output schema. Objects merge into structured content already set.
func (r *Response) WithStructuredContent(value any) *Response {
	value = plainJSON(value)
	existing, wasObject := r.structured.(map[string]any)
	added, isObject := value.(map[string]any)
	if wasObject && isObject {
		for key, item := range added {
			existing[key] = item
		}

		return r
	}
	r.structured = value

	return r
}

// WithMeta sets a _meta entry on the result. To set one on a single piece of
// content, use [Content.WithMeta].
func (r *Response) WithMeta(key string, value any) *Response {
	r.meta = withEntry(r.meta, key, value)

	return r
}

// AsAssistant marks every message as the assistant's, for a prompt.
func (r *Response) AsAssistant() *Response {
	for i := range r.content {
		r.content[i] = r.content[i].AsAssistant()
	}

	return r
}

func (r *Response) IsError() bool {
	return r.isError
}

func (r *Response) Content() []Content {
	return r.content
}

// StructuredContent is the structured content as plain JSON values, or nil.
func (r *Response) StructuredContent() any {
	return r.structured
}

// Text is the text of every piece of text content, one per line.
func (r *Response) Text() string {
	var texts []string
	for _, content := range r.content {
		if content.kind == textContent {
			texts = append(texts, content.text)
		}
	}

	return strings.Join(texts, "\n")
}

// plainJSON is value as the maps, slices, strings, float64s, and bools JSON
// decodes to, so structs and maps merge and compare alike.
func plainJSON(value any) any {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	var plain any
	if err := json.Unmarshal(encoded, &plain); err != nil {
		return nil
	}

	return plain
}
