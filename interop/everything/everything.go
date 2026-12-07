// Package everything is a laravel-go-mcp server with the tools, resources
// and prompts that the official MCP conformance suite calls, mirroring the
// everything-server of the official Go SDK, plus a few that the interop tests
// use. It also builds the Laravel application that serves it.
package everything

import (
	"encoding/base64"
	"fmt"
	"net/http"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/crypt"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"

	mcp "github.com/reusserdesign/laravel-go-mcp"
)

// Path is where the application serves the server over Streamable HTTP.
const Path = "/mcp"

// Handle is the server's mcp:start handle.
const Handle = "everything"

// Base64 files from the conformance suite's examples.
const (
	imageBase64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8DwHwAFBQIAX8jx0gAAAABJRU5ErkJggg=="
	audioBase64 = "UklGRiYAAABXQVZFZm10IBAAAAABAAEAQB8AAAB9AAACABAAZGF0YQIAAAA="
)

// Image is a 1x1 red PNG.
func Image() []byte { return decode(imageBase64) }

// Audio is a short silent WAV.
func Audio() []byte { return decode(audioBase64) }

func decode(s string) []byte {
	data, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		panic(err)
	}

	return data
}

// Server is the server under test. pageSize sets its page size, 0 for the
// default.
func Server(pageSize int) *mcp.Server {
	return &mcp.Server{
		Name:         "mcp-conformance-test-server",
		Version:      "1.0.0",
		Instructions: "A server for conformance and interop tests.",
		PageSize:     pageSize,
		Tools: []mcp.Tool{
			SimpleText{}, ImageContent{}, AudioContent{}, EmbeddedResource{}, MultipleContent{},
			WithLogging{}, WithProgress{}, ErrorHandling{}, JSONSchema202012{}, XMcpHeader{},
			StreamingElicitation{}, LoggingTool{}, Add{}, Weather{}, Failing{},
		},
		Resources: []mcp.Resource{StaticText{}, StaticBinary{}, Template{}, Watched{}},
		Prompts:   []mcp.Prompt{SimplePrompt{}, ArgumentsPrompt{}, EmbeddedResourcePrompt{}, ImagePrompt{}},
		Skills: []mcp.Skill{mcp.InlineSkill{
			Name:         "weather-report",
			Description:  "Writes a weather report. Use it when asked for a forecast.",
			Instructions: "Call weather for each city, then summarize in two sentences.",
		}},
	}
}

// Env is the environment the application runs with: appURL is where it's
// served, which the OAuth metadata names.
func Env(appURL string, more map[string]string) *config.Env {
	vars := map[string]string{
		"APP_NAME":          "Everything",
		"APP_URL":           appURL,
		"APP_ENV":           "local",
		"APP_DEBUG":         "false",
		"APP_KEY":           crypt.GenerateKey(crypt.AES256CBC),
		"CACHE_STORE":       "memory",
		"SESSION_DRIVER":    "memory",
		"QUEUE_CONNECTION":  "sync",
		"OTEL_SDK_DISABLED": "true",
		"LOG_CHANNEL":       "stderr",
		"LOG_LEVEL":         "error",
	}
	for k, v := range more {
		vars[k] = v
	}

	return config.NewEnv(vars)
}

// App builds the application serving Server(pageSize) at [Path] and as the
// local server [Handle], with options added, such as middleware.
func App(env *config.Env, pageSize int, middleware []web.Middleware, options ...mcp.Option) (*laravel.App, error) {
	options = append([]mcp.Option{
		mcp.Web(Path, Server(pageSize), middleware...),
		mcp.Local(Handle, Server(pageSize)),
	}, options...)

	return laravel.New(laravel.Options{Env: env, Packages: []laravel.Package{mcp.New(options...)}})
}

// RequireToken is middleware that answers 401 unless the request carries
// the bearer token.
func RequireToken(token string) web.Middleware {
	return web.MiddlewareFunc(func(r *web.Request, next web.Next) *web.Response {
		if r.Header.Get("Authorization") != "Bearer "+token {
			return web.JSON(map[string]any{"message": "Unauthenticated."}).WithStatus(http.StatusUnauthorized)
		}

		return next(r)
	})
}

// Tools.

type SimpleText struct{}

func (SimpleText) Name() string        { return "test_simple_text" }
func (SimpleText) Description() string { return "Tests simple text content response" }
func (SimpleText) Handle(*mcp.Request) (*mcp.Response, error) {
	return mcp.Text("This is a simple text response for testing."), nil
}

type ImageContent struct{}

func (ImageContent) Name() string        { return "test_image_content" }
func (ImageContent) Description() string { return "Tests image content response" }
func (ImageContent) Handle(*mcp.Request) (*mcp.Response, error) {
	return mcp.Image(Image(), "image/png"), nil
}

type AudioContent struct{}

func (AudioContent) Name() string        { return "test_audio_content" }
func (AudioContent) Description() string { return "Tests audio content response" }
func (AudioContent) Handle(*mcp.Request) (*mcp.Response, error) {
	return mcp.Audio(Audio(), "audio/wav"), nil
}

type EmbeddedResource struct{}

func (EmbeddedResource) Name() string        { return "test_embedded_resource" }
func (EmbeddedResource) Description() string { return "Tests embedded resource content response" }
func (EmbeddedResource) Handle(*mcp.Request) (*mcp.Response, error) {
	return mcp.Text("This is an embedded resource").AsResource("test://embedded-resource", "text/plain"), nil
}

type MultipleContent struct{}

func (MultipleContent) Name() string { return "test_multiple_content_types" }
func (MultipleContent) Description() string {
	return "Tests response with multiple content types (text, image, resource)"
}
func (MultipleContent) Handle(*mcp.Request) (*mcp.Response, error) {
	return mcp.Text("This is text content").
		And(mcp.Image(Image(), "image/png")).
		And(mcp.Text("This is an embedded resource").AsResource("test://embedded-in-multiple", "text/plain")), nil
}

type WithLogging struct{}

func (WithLogging) Name() string        { return "test_tool_with_logging" }
func (WithLogging) Description() string { return "Tests tool that emits log messages during execution" }
func (WithLogging) Handle(r *mcp.Request) (*mcp.Response, error) {
	for _, message := range []string{"Tool execution started", "Tool processing data", "Tool execution completed"} {
		if err := r.Notify("notifications/message", map[string]any{"level": "info", "data": message}); err != nil {
			return nil, err
		}
	}

	return mcp.Text("Tool with logging executed successfully"), nil
}

type WithProgress struct{}

func (WithProgress) Name() string        { return "test_tool_with_progress" }
func (WithProgress) Description() string { return "Tests tool that reports progress notifications" }
func (WithProgress) Handle(r *mcp.Request) (*mcp.Response, error) {
	for _, done := range []float64{0, 50, 100} {
		if err := r.Progress(done, 100, fmt.Sprintf("Completed step %.0f of 100", done)); err != nil {
			return nil, err
		}
	}

	return mcp.Text(fmt.Sprint(r.Meta()["progressToken"])), nil
}

type ErrorHandling struct{}

func (ErrorHandling) Name() string        { return "test_error_handling" }
func (ErrorHandling) Description() string { return "Tests error response handling" }
func (ErrorHandling) Handle(*mcp.Request) (*mcp.Response, error) {
	return mcp.Error("This tool intentionally returns an error for testing"), nil
}

type JSONSchema202012 struct{}

func (JSONSchema202012) Name() string { return "json_schema_2020_12_tool" }
func (JSONSchema202012) Description() string {
	return "Tool with JSON Schema 2020-12 features for conformance testing (SEP-1613, SEP-2106)"
}
func (JSONSchema202012) Schema() mcp.Schema {
	return mcp.Schema{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"type":    "object",
		"$defs": map[string]any{
			"address": map[string]any{
				"$anchor": "addressDef",
				"type":    "object",
				"properties": map[string]any{
					"street": map[string]any{"type": "string"},
					"city":   map[string]any{"type": "string"},
				},
			},
		},
		"properties": map[string]any{
			"name":          map[string]any{"type": "string"},
			"address":       map[string]any{"$ref": "#/$defs/address"},
			"contactMethod": map[string]any{"type": "string", "enum": []any{"phone", "email"}},
			"phone":         map[string]any{"type": "string"},
			"email":         map[string]any{"type": "string"},
		},
		"allOf": []any{
			map[string]any{"anyOf": []any{
				map[string]any{"required": []any{"phone"}},
				map[string]any{"required": []any{"email"}},
			}},
		},
		"if": map[string]any{
			"properties": map[string]any{"contactMethod": map[string]any{"const": "phone"}},
			"required":   []any{"contactMethod"},
		},
		"then":                 map[string]any{"required": []any{"phone"}},
		"else":                 map[string]any{"required": []any{"email"}},
		"additionalProperties": false,
	}
}
func (JSONSchema202012) Handle(r *mcp.Request) (*mcp.Response, error) {
	return mcp.Text(fmt.Sprintf("JSON Schema 2020-12 tool called with: %v", r.Arguments())), nil
}

type XMcpHeader struct{}

func (XMcpHeader) Name() string        { return "test_x_mcp_header" }
func (XMcpHeader) Description() string { return "Tests SEP-2243 Mcp-Param-* server-side validation" }
func (XMcpHeader) Schema() mcp.Schema {
	return mcp.Schema{
		"type": "object",
		"properties": map[string]any{
			"region": map[string]any{"type": "string", "description": "mirrored into Mcp-Param-Region", "x-mcp-header": "Region"},
			"level":  map[string]any{"type": "integer", "description": "non-mirrored argument"},
		},
	}
}
func (XMcpHeader) Handle(r *mcp.Request) (*mcp.Response, error) {
	return mcp.Text("region=" + r.String("region")), nil
}

// StreamingElicitation returns a plain result, so its response stream
// carries no requests of the server's own (SEP-2575).
type StreamingElicitation struct{}

func (StreamingElicitation) Name() string { return "test_streaming_elicitation" }
func (StreamingElicitation) Description() string {
	return "Streams progress notifications while a call is in flight (SEP-2575)"
}
func (StreamingElicitation) Handle(r *mcp.Request) (*mcp.Response, error) {
	if err := r.Progress(1, 2, "Working"); err != nil {
		return nil, err
	}

	return mcp.Text("stream observed: result frames only, no top-level requests"), nil
}

// LoggingTool logs only when the request asks for a log level in _meta, as
// SEP-2575 requires of stateless servers.
type LoggingTool struct{}

func (LoggingTool) Name() string { return "test_logging_tool" }
func (LoggingTool) Description() string {
	return "Emits a log message only when the request's _meta sets a log level (SEP-2575)"
}
func (LoggingTool) Handle(r *mcp.Request) (*mcp.Response, error) {
	if level, ok := r.Meta()["io.modelcontextprotocol/logLevel"].(string); ok && level != "" {
		if err := r.Notify("notifications/message", map[string]any{"level": "info", "data": "test_logging_tool executed"}); err != nil {
			return nil, err
		}
	}

	return mcp.Text("Log attempted; the server gates on _meta logLevel."), nil
}

// AddInput is what add is called with.
type AddInput struct {
	A int `json:"a" description:"The first number."`
	B int `json:"b" description:"The second number."`
}

// Rules keeps the numbers small, so the interop tests see validation errors.
func (in *AddInput) Rules() validation.Rules {
	return validation.For(in,
		rule.Field(&in.A, rule.Max(1000).Message("The a argument may not be greater than 1000.")),
		rule.Field(&in.B, rule.Max(1000).Message("The b argument may not be greater than 1000.")),
	)
}

// Add adds two numbers, with structured output.
type Add struct{}

func (Add) Name() string        { return "add_numbers" }
func (Add) Description() string { return "Adds two numbers." }
func (Add) Schema() mcp.Schema  { return mcp.SchemaOf[AddInput]() }
func (Add) OutputSchema() mcp.Schema {
	return mcp.Schema{"type": "object", "properties": map[string]any{"sum": map[string]any{"type": "integer"}}, "required": []any{"sum"}}
}
func (Add) Annotations() mcp.ToolAnnotations {
	return mcp.ToolAnnotations{ReadOnly: true, Idempotent: true}
}
func (Add) Handle(r *mcp.Request) (*mcp.Response, error) {
	input, err := r.Validate[AddInput]()
	if err != nil {
		return nil, err
	}

	return mcp.Structured(map[string]any{"sum": input.A + input.B}), nil
}

// WeatherInput is what weather is called with.
type WeatherInput struct {
	City string `json:"city" description:"The city." header:"City"`
}

// Weather mirrors its city argument in an Mcp-Param-City header.
type Weather struct{}

func (Weather) Name() string        { return "weather" }
func (Weather) Description() string { return "Gets the weather for a city." }
func (Weather) Schema() mcp.Schema  { return mcp.SchemaOf[WeatherInput]() }
func (Weather) Handle(r *mcp.Request) (*mcp.Response, error) {
	return mcp.Text("The weather in " + r.String("city") + " is sunny."), nil
}

// Failing fails with a client error, which the model sees.
type Failing struct{}

func (Failing) Name() string        { return "failing" }
func (Failing) Description() string { return "Always fails." }
func (Failing) Handle(*mcp.Request) (*mcp.Response, error) {
	return nil, web.Errorf(http.StatusNotFound, "The record was not found.")
}

// Resources.

type StaticText struct{}

func (StaticText) Name() string        { return "static-text" }
func (StaticText) Description() string { return "A static text resource for testing" }
func (StaticText) URI() string         { return "test://static-text" }
func (StaticText) Handle(*mcp.Request) (*mcp.Response, error) {
	return mcp.Text("This is the content of the static text resource."), nil
}

type StaticBinary struct{}

func (StaticBinary) Name() string        { return "static-binary" }
func (StaticBinary) Description() string { return "A static binary resource (image) for testing" }
func (StaticBinary) URI() string         { return "test://static-binary" }
func (StaticBinary) MimeType() string    { return "image/png" }
func (StaticBinary) Handle(*mcp.Request) (*mcp.Response, error) {
	return mcp.Blob(Image()), nil
}

type Template struct{}

func (Template) Name() string        { return "template" }
func (Template) Description() string { return "A resource template with parameter substitution" }
func (Template) URITemplate() string { return "test://template/{id}/data" }
func (Template) MimeType() string    { return "application/json" }
func (Template) Complete(_, value string, _ map[string]string) []string {
	return mcp.CompleteFrom(value, "1", "2", "42", "123")
}
func (Template) Handle(r *mcp.Request) (*mcp.Response, error) {
	id := r.String("id")

	return mcp.Text(fmt.Sprintf(`{"id": "%s", "templateTest": true, "data": "Data for ID: %s"}`, id, id)), nil
}

type Watched struct{}

func (Watched) Name() string        { return "watched-resource" }
func (Watched) Description() string { return "A resource that auto-updates every 3 seconds" }
func (Watched) URI() string         { return "test://watched-resource" }
func (Watched) Handle(*mcp.Request) (*mcp.Response, error) {
	return mcp.Text("Watched resource content"), nil
}

// Prompts.

type SimplePrompt struct{}

func (SimplePrompt) Name() string        { return "test_simple_prompt" }
func (SimplePrompt) Title() string       { return "Simple Test Prompt" }
func (SimplePrompt) Description() string { return "A simple prompt without arguments" }
func (SimplePrompt) Handle(*mcp.Request) (*mcp.Response, error) {
	return mcp.Text("This is a simple prompt for testing."), nil
}

type ArgumentsPrompt struct{}

func (ArgumentsPrompt) Name() string        { return "test_prompt_with_arguments" }
func (ArgumentsPrompt) Title() string       { return "Prompt With Arguments" }
func (ArgumentsPrompt) Description() string { return "A prompt with required arguments" }
func (ArgumentsPrompt) Arguments() []mcp.Argument {
	return []mcp.Argument{
		{Name: "arg1", Description: "First test argument", Required: true},
		{Name: "arg2", Description: "Second test argument", Required: true},
	}
}
func (ArgumentsPrompt) Complete(argument, value string, _ map[string]string) []string {
	if argument == "arg1" {
		return mcp.CompleteFrom(value, "alpha", "alpine", "beta")
	}

	return nil
}
func (ArgumentsPrompt) Handle(r *mcp.Request) (*mcp.Response, error) {
	return mcp.Text(fmt.Sprintf("Prompt with arguments: arg1='%s', arg2='%s'", r.String("arg1"), r.String("arg2"))), nil
}

type EmbeddedResourcePrompt struct{}

func (EmbeddedResourcePrompt) Name() string  { return "test_prompt_with_embedded_resource" }
func (EmbeddedResourcePrompt) Title() string { return "Prompt With Embedded Resource" }
func (EmbeddedResourcePrompt) Description() string {
	return "A prompt that includes an embedded resource"
}
func (EmbeddedResourcePrompt) Arguments() []mcp.Argument {
	return []mcp.Argument{{Name: "resourceUri", Description: "URI of the resource to embed", Required: true}}
}
func (EmbeddedResourcePrompt) Handle(r *mcp.Request) (*mcp.Response, error) {
	return mcp.Text("Embedded resource content for testing.").AsResource(r.String("resourceUri"), "text/plain").
		And(mcp.Text("Please process the embedded resource above.")), nil
}

type ImagePrompt struct{}

func (ImagePrompt) Name() string        { return "test_prompt_with_image" }
func (ImagePrompt) Title() string       { return "Prompt With Image" }
func (ImagePrompt) Description() string { return "A prompt that includes image content" }
func (ImagePrompt) Handle(*mcp.Request) (*mcp.Response, error) {
	return mcp.Image(Image(), "image/png").And(mcp.Text("Please analyze the image above.")), nil
}
