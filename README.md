# laravel-go-mcp

Serve [Model Context Protocol](https://modelcontextprotocol.io) servers from a [Laravel for Go](https://go.laravel.com) application. AI clients, such as Claude, can then call the app's tools, read its resources and use its prompts.

It is a port of [`laravel/mcp`](https://github.com/laravel/mcp): servers, tools, resources and prompts, `Mcp::web` and `Mcp::local`, `mcp:start`, `mcp:inspector` and test assertions, written the Go way. See [Compared with laravel/mcp](#compared-with-laravelmcp).

- Protocol `2026-07-28`, which is stateless (`server/discover`, `_meta` on every request). Clients of `2025-03-26` to `2025-11-25` connect with `initialize` and are served without sessions.
- Streamable HTTP on a web route, behind your own middleware. A call answers with JSON. It changes to a server-sent event (SSE) stream when the call sends a notification, such as progress.
- stdio with `mcp:start {handle}`.
- Tools, resources, URI-template resources and prompts. JSON Schema for tool input and output, content types, tool annotations, icons, completions, pagination and cache hints.
- A per-call tool authorization hook, and RFC 9728 protected resource metadata for OAuth.
- An `mcptest` package to test servers without HTTP.

## Install

```sh
go get github.com/reusserdesign/laravel-go-mcp
```

It needs `go.laravel.com` v0.2.0 and Go 1.27. It adds no other dependencies.

## Define a server

A tool is a type with `Description` and `Handle`. The name, title, schema and other settings come from optional methods, like `laravel.Command`.

```go
package mcpservers

import mcp "github.com/reusserdesign/laravel-go-mcp"

type WeatherInput struct {
	Location string `json:"location" description:"The city, such as Tokyo."`
	Units    string `json:"units,omitzero" enum:"celsius,fahrenheit" default:"celsius"`
}

func (f *WeatherInput) Rules() validation.Rules {
	return validation.For(f, rule.Field(&f.Location, rule.Required.Message("Name a location."), rule.Max(100)))
}

// CurrentWeatherTool is called "current-weather" and titled "Current Weather Tool".
type CurrentWeatherTool struct{}

func (CurrentWeatherTool) Description() string { return "Gets the current weather for a location." }
func (CurrentWeatherTool) Schema() mcp.Schema  { return mcp.SchemaOf[WeatherInput]() }

func (CurrentWeatherTool) Annotations() mcp.ToolAnnotations {
	return mcp.ToolAnnotations{ReadOnly: true, OpenWorld: new(false)}
}

func (CurrentWeatherTool) Handle(r *mcp.Request) (*mcp.Response, error) {
	input, err := r.Validate[WeatherInput]()
	if err != nil {
		return nil, err // The model sees each validation message.
	}

	return mcp.Text("The weather in " + input.Location + " is sunny."), nil
}

func Weather() *mcp.Server {
	return &mcp.Server{
		Name:         "Weather Server",
		Version:      "1.0.0",
		Instructions: "Call current-weather before you answer questions about today's weather.",
		Tools:        []mcp.Tool{CurrentWeatherTool{}},
		Resources:    []mcp.Resource{GuidelinesResource{}, CityResource{}},
		Prompts:      []mcp.Prompt{DescribeWeatherPrompt{}},
	}
}
```

### Tools

Optional methods: `Name`, `Title`, `Schema`, `OutputSchema`, `Annotations`, `Icons`, `Meta` and `ShouldRegister(*mcp.Request) bool`.

- **Schema.** `mcp.SchemaOf[T]()` builds the schema from struct tags. A field is required unless its `json` tag has `omitempty` or `omitzero`. Other tags are `description`, `title`, `format`, `pattern`, `enum` (comma list), `default`, `min` and `max` (length for strings, items for slices, value for numbers), and `header` (mirrors the argument in an `Mcp-Param-*` header). For anything else, return a literal `mcp.Schema{...}` map.
- **Arguments.** Use `r.Validate[T]()` (bind plus the type's `Rules`), `r.ValidateInto(&dst, fields...)`, `r.Bind[T]()`, `r.Get("a.b.0")` or `r.String("key")`.
- **Responses.** Use `mcp.Text`, `JSON`, `Structured` (structured content, mirrored as text), `Image`, `Audio`, `Blob`, `Link`, `Error` and `Many(...Content)`. Join them with `.And(...)`.
- **Errors.** An error from `Handle` becomes a tool result with `isError: true`. The model sees validation messages and the message of 4xx errors (`web.Errorf(404, "...")`). Other errors show "An internal server error occurred." and are reported, unless `APP_DEBUG` is on.
- **Progress.** `r.Progress(done, total, "Importing Paris...")` sends `notifications/progress` when the client asked for it. On HTTP, this turns the answer into an SSE stream.
- **Cancellation.** `r` is a `context.Context`. A long tool must stop when `r.Done()` closes. It closes when a stdio client sends `notifications/cancelled` or an HTTP client disconnects.

### Resources and prompts

A resource has `Description` and `Handle`. Optional methods: `URI` (default `file://resources/{name}`), `URITemplate` (such as `weather://cities/{city}`; template variables come through `r.String("city")`), `MimeType` (default `text/plain`), `Complete(argument, value, context)`, `Annotations`, `Size`, `Cache`, `Icons`, `Meta` and `ShouldRegister`.

A prompt has `Description` and `Handle`, plus an optional `Arguments() []mcp.Argument`. Return messages with `mcp.Many(mcp.TextContent("...").AsAssistant(), mcp.TextContent("..."))`.

### Server options

`Server` is a struct literal: `Name`, `Version` (default `0.0.1`), `Title`, `Description`, `WebsiteURL`, `Instructions`, `Icons` (a relative `Src` resolves against `APP_URL`), `PageSize` (default 50), `Cache` and `CacheMethods` (cache hints such as `mcp.CachePublic(30*time.Second)`), `Extensions` and `AuthorizeTool`. Two tools or two prompts with one name, or a malformed URI template, stop the app at startup.

## Serve over HTTP and stdio

In `bootstrap/app.go`:

```go
Packages: []laravel.Package{
	mcp.New(
		mcp.Web("/mcp/weather", mcpservers.Weather(), passport.Authenticate[models.User]()),
		mcp.Local("weather", mcpservers.Weather()),
	),
},
```

- `mcp.Web(path, server, middleware...)` registers `POST path` as a bare route: no session, no CSRF and no prefix. Add authentication and rate limiting as middleware. `GET` gives 405, because the server never opens a stream that the client did not ask for.
- `mcp.Local(handle, server)` serves the server with `laravel mcp:start weather` (or `./app mcp:start weather`). Configure MCP clients to run that command.
- `laravel mcp:inspector weather` or `laravel mcp:inspector /mcp/weather` opens the MCP Inspector.

### Environment

| Variable | Default | Effect |
| --- | --- | --- |
| `MCP_ALLOWED_ORIGINS` | empty | Origins (besides `APP_URL`) whose web pages may call the endpoints. `*` allows any. Other origins get 403. |
| `MCP_AUTHORIZATION_SERVERS` | empty | OAuth authorization servers. When set, the package publishes `/.well-known/oauth-protected-resource[/path]` and a 401 carries `WWW-Authenticate: Bearer resource_metadata="..."`. |
| `MCP_SCOPES` | empty | `scopes_supported` in that metadata. |

Lists use commas or spaces. `mcp.Configure(func(*mcp.Config))` changes them in code.

## Authentication and Passport

Guard the route with any middleware that sets the user, such as `auth.Via(guard)` or the bearer middleware of [laravel-go-passport](https://github.com/reusserdesign/laravel-go-passport). Tools read the user with `r.User[models.User]()` (nil for guests) or `r.Authenticated[models.User]()` (an error the model sees). `ShouldRegister` can hide a tool from some users.

`Server.AuthorizeTool` runs before every tool call:

```go
AuthorizeTool func(r *mcp.Request, tool mcp.ToolInfo) error
```

`r` is the call's context. `r.HTTP()` is the `*web.Request` (nil over stdio and in `mcptest`). `tool` has `Name`, `Title`, `ReadOnly` and `Annotations`. A returned error becomes a tool error result, shown like a `Handle` error. Use a 403 `web.Errorf` so the model sees the message.

With passport, which this package does not import:

```go
server := &mcp.Server{
	Name:  "Weather Server",
	Tools: []mcp.Tool{CurrentWeatherTool{}},
	AuthorizeTool: func(r *mcp.Request, tool mcp.ToolInfo) error {
		return passport.AuthorizeTool(r.HTTP(), tool.Name, tool.ReadOnly)
	},
}
```

```env
MCP_AUTHORIZATION_SERVERS=https://app.example.com
MCP_SCOPES=mcp:read,mcp:write
```

A client without a token gets 401 with the `resource_metadata` link. It reads the metadata, signs in with passport and calls again with the bearer token. Passport then checks the read or write scope on each call.

## Testing

Use `mcptest` to call a server as a client would, without HTTP. It needs a context that carries the app, such as `laraveltest.Client.Context()`:

```go
func TestCurrentWeather(t *testing.T) {
	app := laraveltest.New(t, bootstrap.Options())
	client := mcptest.New(t, app.Context(), mcpservers.Weather())

	client.Tool(CurrentWeatherTool{}, map[string]any{"location": "Tokyo"}).
		AssertOK().
		AssertSee("The weather in Tokyo")

	client.Tool(CurrentWeatherTool{}, map[string]any{}).
		AssertHasErrors("Name a location.")

	client.ActingAs(&models.User{ID: 1}).Tools().AssertRegistered("current-weather")
}
```

`Client` has `Tool`, `ToolNamed`, `Prompt`, `PromptNamed`, `Resource`, `Tools`, `Prompts`, `Resources`, `Request` (any method), `ActingAs` and `WithClientCapabilities`. `Response` has `AssertOK`, `AssertHasErrors`, `AssertSee`, `AssertDontSee`, `AssertErrorCode`, `AssertStructuredContent*`, `AssertSentNotification`, `AssertNotificationCount`, `AssertSentProgress`, `AssertName`, `AssertTitle` and `AssertDescription`.

To test the HTTP layer (headers, middleware, status codes), post to the route with `laraveltest` as usual. See `http_test.go`.

## Why the protocol is implemented here

The official `github.com/modelcontextprotocol/go-sdk` (v1.7+) supports `2026-07-28`. This package does not use it, for these reasons:

- **Wire control.** Clients and tests depend on details that the SDK does differently or does not expose: the `Mcp-*` header mirror checks (`-32020`), `resultType` and cache hints on every result, `serverInfo` in `_meta`, the HTTP status for each error code, and the change from JSON to SSE on the first notification.
- **Framework fit.** Handlers get a `*web.Request` with the app's auth guard, validation (`r.Validate`), error statuses (`web.Errorf`) and error reporting. With the SDK, an adapter layer would be needed between its handler types and Laravel's.
- **Dependencies.** The SDK brings about 8 modules (JWT, a JSON Schema library, URI templates, OAuth2 and others). This package uses only the framework and the standard library, including `encoding/json/v2`.

The package is about 3,300 lines with comments, plus 670 for `mcptest`.

## Compared with laravel/mcp

The same:

- Servers with a name, version, instructions, tools, resources and prompts. Web servers with `mcp.Web`, local servers with `mcp.Local`.
- `mcp:start` and `mcp:inspector`.
- Tool input and output schemas, annotations (read-only, destructive, idempotent, open world), `ShouldRegister`, validation messages shown to the model, and text, image, audio, blob and structured responses.
- Resources with URIs, URI templates and MIME types. Prompts with arguments.
- Testing a server without HTTP, with `AssertOK`, `AssertSee`, `AssertHasErrors` and `ActingAs`.

Different:

- Servers are struct literals, not classes. Tools, resources and prompts are types with optional methods instead of attributes and properties.
- Schemas come from struct tags (`mcp.SchemaOf[T]`) or a literal map, not the `JsonSchema` builder.
- Progress uses `r.Progress(...)` instead of yielding notifications from a generator.
- Middleware goes to `mcp.Web` as arguments, not `->middleware(...)`.
- OAuth comes from [laravel-go-passport](https://github.com/reusserdesign/laravel-go-passport) and `MCP_AUTHORIZATION_SERVERS`, not `Mcp::oauthRoutes()`.
- A duplicate name is a startup error.
- There are no `make:mcp-*` generators.
- It adds the stateless `2026-07-28` protocol, cache hints and a per-call `AuthorizeTool` hook.
