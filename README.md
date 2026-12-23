# laravel-go-mcp

Serve [Model Context Protocol](https://modelcontextprotocol.io) servers from a [Laravel for Go](https://go.laravel.com) application, and connect to other MCP servers from it. AI clients, such as Claude, can then call the app's tools, read its resources, use its prompts and skills, and open its MCP Apps.

It is a port of [`laravel/mcp`](https://github.com/laravel/mcp) v1: servers, tools, resources, prompts, skills, MCP Apps, tool search, the MCP client with OAuth, `Mcp::web`, `Mcp::local`, `Mcp::oauthRoutes`, the `mcp:*` and `make:mcp-*` commands and the test assertions, written the Go way. See [Compared with laravel/mcp](#compared-with-laravelmcp).

- Protocol `2026-07-28`, which is stateless (`server/discover`, `_meta` on every request). Clients of `2025-03-26` to `2025-11-25` connect with `initialize` and are served without sessions.
- Streamable HTTP on a web route, behind your own middleware. A call answers with JSON. It changes to a server-sent event (SSE) stream when the call sends a notification, such as progress.
- stdio with `mcp:start {handle}`.
- Tools, resources, URI-template resources, prompts and skills. JSON Schema for tool input and output, content types (including resource links and embedded resources), tool and resource annotations, icons, completions, pagination with `per_page`, cache hints and `Mcp-Param-*` header mirroring.
- MCP Apps: app resources with their CSP, permissions and sandbox domain, linked from tools.
- Tool search: `search_tools` and `execute_tools` in front of a large catalog.
- OAuth: protected resource metadata, and optionally authorization server metadata with dynamic client registration. A per-call tool authorization hook.
- A `client` package to call other MCP servers over HTTP or stdio, with OAuth, caching and a test fake.
- An `mcptest` package to test servers without HTTP.

## Install

```sh
go get github.com/reusserdesign/laravel-go-mcp
```

It needs `go.laravel.com` v0.5.0 and Go 1.27. It adds no other dependencies.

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

Optional methods: `Name`, `Title`, `Schema`, `OutputSchema`, `Annotations`, `Icons`, `Meta`, `RendersApp` (see [MCP Apps](#mcp-apps)) and `ShouldRegister(*mcp.Request) bool`.

- **Schema.** `mcp.SchemaOf[T]()` builds the schema from struct tags. A field is required unless its `json` tag has `omitempty` or `omitzero`. Other tags are `description`, `title`, `format`, `pattern`, `enum` (comma list), `default`, `min` and `max` (length for strings, items for slices, value for numbers), and `header` (mirrors the argument in an `Mcp-Param-*` header). For anything else, return a literal `mcp.Schema{...}` map.
- **Arguments.** Use `r.Validate[T]()` (bind plus the type's `Rules`), `r.ValidateInto(&dst, fields...)`, `r.Bind[T]()`, `r.Get("a.b.0")` or `r.String("key")`. With `Server.ValidateInput`, every call's arguments are also checked against the input schema before the tool runs.
- **Responses.** Use `mcp.Text`, `JSON`, `Structured` (structured content, mirrored as text), `Image`, `Audio`, `Blob`, `Error` and `Many(...Content)`, and join them with `.And(...)`. Link to a resource with `mcp.LinkTo(r, resource)` or `mcp.Link(mcp.ResourceLink{...})`, embed its contents with `mcp.Embed(r, resource, variables)` (in a tool or prompt: a resource that answers with an embedded resource fails its read, as upstream), turn text into an embedded resource with `.AsResource(uri, mimeType)`, and read media with `mcp.FromStorage(r, path, disk)`. `.WithMeta`, `.WithAnnotations` and `.AsAssistant` apply to the whole response. `.MergeAnnotations` sets only the annotations given, keeping an embedded resource's own, as upstream's `annotations:` argument does.
- **Errors.** An error from `Handle` becomes a tool result with `isError: true`. The model sees validation messages and the message of 4xx errors (`web.Errorf(404, "...")`). Other errors show "An internal server error occurred." and are reported, unless `APP_DEBUG` is on.
- **Progress.** `r.Progress(done, total, "Importing Paris...")` sends `notifications/progress` when the client asked for it. On HTTP, this turns the answer into an SSE stream.
- **Cancellation.** `r` is a `context.Context`. A long tool must stop when `r.Done()` closes. It closes when a stdio client sends `notifications/cancelled` or an HTTP client disconnects.

### Resources and prompts

A resource has `Description` and `Handle`. Optional methods: `URI` (default `file://resources/{name}`), `URITemplate` (such as `weather://cities/{city}`; template variables come through `r.String("city")`), `MimeType` (default `text/plain`), `Complete(argument, value, context)` (`mcp.CompleteFrom(value, candidates...)` matches a fixed list), `Annotations` (audience, priority from 0 to 1, last modified), `Size`, `Cache`, `Icons`, `Meta`, `App` (see [MCP Apps](#mcp-apps)) and `ShouldRegister`.

A prompt has `Description` and `Handle`, plus an optional `Arguments() []mcp.Argument`. Return messages with `mcp.Many(mcp.TextContent("...").AsAssistant(), mcp.TextContent("..."))`.

### Server options

`Server` is a struct literal: `Name`, `Version` (default `0.0.1`), `Title`, `Description`, `WebsiteURL`, `Instructions`, `Icons` (a relative `Src` resolves against `APP_URL`), `Tools`, `Resources`, `Prompts`, `Skills`, `PageSize` (default 50) and `MaxPageSize` (the most a client may ask for with `per_page`), `Cache` and `CacheMethods` (cache hints such as `mcp.CachePublic(30*time.Second)`), `Extensions`, `Capabilities`, `ValidateInput` and `AuthorizeTool`. Duplicate names, names the spec doesn't allow, a malformed URI template, an `x-mcp-header` a client can't honor, or annotations out of range stop the app at startup.

### Skills

A skill is a directory with a `SKILL.md` whose YAML frontmatter names and describes it, plus any files it refers to. Clients list skills with `skills/list`, get one with `skills/get`, and read their files as `skill://{name}/{file}` resources. The server advertises `io.modelcontextprotocol/skills`.

```go
type WeatherReportSkill struct{}

func (WeatherReportSkill) Path() string { return "skills/weather-report" } // resources/skills/weather-report
```

Optional methods: `FS() fs.FS` (read the directory from an `embed.FS`), `URI` and `ShouldRegister`. `mcp.SkillDirectory(path)` and `mcp.EmbeddedSkill(fsys, dir)` need no type of their own. A skill with invalid frontmatter, too many files, or a name that doesn't match its directory is reported and left out.

`mcp.InlineSkill` builds a skill from its contents instead of a directory, such as one stored in a database. Its `SKILL.md` frontmatter comes from `Name` and `Description`, followed by `Instructions`, and the keys of `Files` are paths in the skill. It has the same name, description and size rules. Embed it in a type with `ShouldRegister` to offer it to some callers only.

```go
mcp.InlineSkill{
	Name:         "deploy",
	Description:  "Deploy the app to staging, then production.",
	Instructions: "# Deploy",
	Files:        map[string]string{"references/steps.md": "1. Run the tests.\n2. Ship it.\n"},
}
```

For skills that change while the server runs, such as ones kept in a database or written for the caller, set `SkillsFor`, which builds them for each request, as upstream's `Server::boot()` does with `Skill::make`:

```go
server.SkillsFor = func(r *mcp.Request) ([]mcp.Skill, error) {
	var skills []mcp.Skill
	for _, stored := range storedSkills(r) {
		skills = append(skills, mcp.InlineSkill{Name: stored.Name, Description: stored.Description, Instructions: stored.Body})
	}
	return skills, nil
}
```

### MCP Apps

An app resource is HTML that hosts render in a sandbox. A resource with an `App() mcp.AppMeta` method is one: its URI defaults to `ui://resources/{name}`, its MIME type to `text/html;profile=mcp-app`, and its listing and contents carry the CSP, permissions, sandbox domain and border preference in `_meta.ui`. A tool's `RendersApp() mcp.AppLink` shows its results in the app.

```go
func (DashboardApp) App() mcp.AppMeta {
	return mcp.AppMeta{
		CSP:         mcp.CSP{ConnectDomains: []string{"https://api.weather.example"}},
		Permissions: []mcp.Permission{mcp.PermissionGeolocation},
		Libraries:   []mcp.Library{mcp.Tailwind},
	}
}

func (DashboardApp) Handle(r *mcp.Request) (*mcp.Response, error) {
	return mcp.View(r, "mcp.dashboard-app", nil) // {{ mcpApp }} in the view loads the SDK and libraries
}
```

`mcp.App(r, mcp.AppPage{...})` writes the page without a view, and `mcp.HTML(r, path)` reads one from `resources/`. Both load the MCP App SDK (`createMcpApp`) of laravel/mcp.

### Tool search

A server with many tools can put them behind `search_tools` and `execute_tools`, so the model searches the catalog instead of reading every definition:

```go
catalog := mcp.ToolSearch{Catalog: []mcp.Tool{CreateInvoiceTool{}, RefundOrderTool{}}}
server.Tools = append(server.Tools, catalog.Tools()...)
```

Catalog tools keep `ShouldRegister`, and `AuthorizeTool` checks each executed call. `MaxToolCalls` (10) and `MaxOutputBytes` (64 KiB) bound a call.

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
- `laravel mcp:inspector weather`, `laravel mcp:inspector /mcp/weather` or `laravel mcp:inspector https://...` opens the MCP Inspector, with `--host` and `--port`.
- `laravel mcp:list` lists the servers and what each offers; `-v` names every tool, resource, prompt and skill.
- `make:mcp-server`, `make:mcp-tool`, `make:mcp-resource`, `make:mcp-prompt`, `make:mcp-app-resource` (with its view) and `make:mcp-skill` (with its `SKILL.md`) write stubs under `mcp/`. They take `CurrentWeather` or `current-weather` and overwrite only with `--force`.
- `mcp:start` refuses to run when `LOG_CHANNEL` includes `stdout`, which would corrupt the protocol.

### Environment

| Variable | Default | Effect |
| --- | --- | --- |
| `MCP_ALLOWED_ORIGINS` | empty | Origins (besides `APP_URL`) whose web pages may call the endpoints. `*` allows any. Other origins get 403. |
| `MCP_AUTHORIZATION_SERVERS` | empty | OAuth authorization servers. When set, the package publishes `/.well-known/oauth-protected-resource[/path]` and a 401 carries `WWW-Authenticate: Bearer resource_metadata="..."`. |
| `MCP_SCOPES` | empty | `scopes_supported` in that metadata, and `scope` in the 401's challenge. |
| `MCP_AUTHORIZATION_SERVER` | `APP_URL` | The issuer, with `mcp.OAuth`. |
| `MCP_REDIRECT_DOMAINS` | `*` | With `mcp.OAuth`, prefixes registered redirect URIs must start with. Listing `http://localhost` allows any loopback port. |
| `MCP_CUSTOM_SCHEMES` | empty | With `mcp.OAuth`, schemes of native clients' redirect URIs, such as `cursor` or `vscode`. |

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

### Without passport: `mcp.OAuth`

With another OAuth implementation, `mcp.OAuth` does what `Mcp::oauthRoutes()` does: it publishes authorization server metadata at `/.well-known/oauth-authorization-server[/path]`, points the protected resource metadata at it, and serves dynamic client registration at `/oauth/register`, checking redirect URIs as upstream does. Your `Register` hook stores the client.

```go
mcp.OAuth(mcp.OAuthServer{
	AuthorizationEndpoint: "/oauth/authorize",
	TokenEndpoint:         "/oauth/token",
	Register: func(r *web.Request, registration mcp.ClientRegistration) (mcp.RegisteredClient, error) {
		return clients.CreatePublic(r, registration.Name, registration.RedirectURIs)
	},
}),
```

`mcp.DenyFraming{}` is middleware that keeps consent pages out of frames. `Config.ResourceMetadataURL` points the 401 elsewhere.

## Call other MCP servers

The `client` package connects to MCP servers over Streamable HTTP or stdio, as laravel/mcp's `Client` does:

```go
import "github.com/reusserdesign/laravel-go-mcp/client"

github := client.Web("https://api.githubcopilot.com/mcp/", client.WithToken(token), client.OnlyTools("search_*"))
playwright := client.Local("npx", []string{"-y", "@playwright/mcp@latest", "--headless"})

tools, err := github.Tools(ctx)
result, err := github.CallTool(ctx, "search_issues", map[string]any{"query": "is:open"})
fmt.Println(result.Text())
```

A client probes `server/discover` and falls back to `initialize` for `2025-11-25` and `2025-06-18` servers. It also has `Ping`, `Prompts`, `GetPrompt`, `Resources`, `ResourceTemplates`, `ReadResource`, `ServerInfo`, `Capabilities` and `Instructions`. Options include `WithHeaders`, `WithTokenSource`, `WithTimeout`, `WithProtocolVersion`, `ExceptTools` and `WithCache(client.LaravelCache(""))`, which caches what servers mark cacheable.

`client.NewManager(map[string]client.Config{...})` builds named clients from config, like `Mcp::client('github')`. A server that needs authorization answers with an `*client.AuthorizationRequiredError`; `c.OAuth()` discovers its authorization server, registers dynamically, runs the authorization code flow with PKCE, refreshes tokens and supports client credentials. `client.NewOAuthRoutes(manager, client.OAuthRoute{Client: "linear", Handler: store})` adds the connect, callback and client metadata routes of `Mcp::oAuthRoutesFor`.

In tests, `clienttest.Serve(t, ctx, server)` connects a client to an `mcp.Server` in memory and records its requests, and `clienttest.NewFake(t)` scripts a server; `manager.Fake("github", fake.Client())` swaps it in.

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

`Client` has `Tool`, `ToolNamed`, `Prompt`, `PromptNamed`, `Resource`, `Skill`, `Tools`, `Prompts`, `Resources`, `Skills`, `Completion`, `Instructions`, `Capabilities`, `ServerInfo`, `Request` (any method), `ActingAs` and `WithClientCapabilities`. `Response` has `AssertOK`, `AssertHasErrors`, `AssertHasNoErrors`, `AssertSee` and `AssertDontSee` (which also read the text of embedded resources), `AssertErrorCode`, `AssertName`, `AssertTitle`, `AssertDescription`, the notification and progress assertions, the completion assertions (`AssertHasCompletions`, `AssertCompletionValues`, `AssertCompletionCount`), `AssertAuthenticated`, `AssertGuest`, `AssertAuthenticatedAs`, and laravel/mcp's structured content assertions: exact, similar, paths, canonicalizing, fragments, missing, structure, and array or object. `Dump` logs a response.

To test the HTTP layer (headers, middleware, status codes), post to the route with `laraveltest` as usual. See `http_test.go`.

## Why the protocol is implemented here

The official `github.com/modelcontextprotocol/go-sdk` (v1.7+) supports `2026-07-28`. This package does not use it, for these reasons:

- **Wire control.** Clients and tests depend on details that the SDK does differently or does not expose: the `Mcp-*` header mirror checks (`-32020`), `resultType` and cache hints on every result, `serverInfo` in `_meta`, the HTTP status for each error code, and the change from JSON to SSE on the first notification.
- **Framework fit.** Handlers get a `*web.Request` with the app's auth guard, validation (`r.Validate`), error statuses (`web.Errorf`) and error reporting. With the SDK, an adapter layer would be needed between its handler types and Laravel's.
- **Dependencies.** The SDK brings about 8 modules (JWT, a JSON Schema library, URI templates, OAuth2 and others). This package uses only the framework and the standard library, including `encoding/json/v2`.

The server package uses only the framework and the standard library, as does the client.

## Compatibility

CI tests the server and the client against the official MCP implementations, from a nested `interop/` module, so the main module still depends on neither.

- **Official Go SDK** (`github.com/modelcontextprotocol/go-sdk` v1.9.0), 260 cases. The SDK client calls this server over Streamable HTTP, stdio pipes and a stdio subprocess, at `2026-07-28` down to `2025-03-26`: tools with every content type, structured output and errors, `Mcp-Param-*` headers, resources, templates, prompts, completions, progress, pagination, skills, and OAuth with PKCE and dynamic registration. This client calls the SDK server, stateless and stateful over HTTP and over stdio, with the same matrix and OAuth discovery. 25 cases are skipped because the client has no API for completions, progress or skills, as in laravel/mcp.
- **Official conformance suite** (`@modelcontextprotocol/conformance` 0.2.0-alpha.11). The server passes 139 of 181 checks at `2026-07-28` and 58 of 67 at `2025-11-25`. The client passes 446 of 471 checks. Every failure is a feature this package doesn't implement, such as multi round-trip requests, tasks, sampling, elicitation, logging, subscriptions and DPoP. `interop/conformance/` lists each one with its reason, and CI fails on any other.

Run them with `cd interop && go test -race ./...` and `interop/conformance/run.sh` (needs Node.js).

## Compared with laravel/mcp

Every feature of laravel/mcp v1 is here:

| laravel/mcp | Here |
| --- | --- |
| `Server` with name, version, instructions, icons, capabilities, extensions, pagination, `Cacheable` | `mcp.Server` struct fields |
| `Tool`, `Resource`, `Prompt`, `#[Name]`, `#[Title]`, `#[Description]`, `#[Uri]`, `#[MimeType]`, `#[Icon]`, `shouldRegister` | Types with optional methods |
| Tool annotations, resource `Audience`, `Priority`, `LastModified` | `ToolAnnotations`, `Annotations` |
| Text, image, audio, blob, structured, JSON, error, resource link, embedded resource, `asResource`, `fromStorage`, `html`, `view` | `mcp.Text`, `Image`, `Audio`, `Blob`, `Structured`, `JSON`, `Error`, `LinkTo`, `Embed`, `AsResource`, `FromStorage`, `HTML`, `View` |
| Progress and notifications from generators | `r.Progress`, `r.Notify` |
| Completions (`match`, `result`) | `Complete` methods, `CompleteFrom` |
| `CursorPaginator`, `per_page` | Cursor pagination with `PageSize` and `MaxPageSize` |
| Skills (`Skill`, `DirectorySkill`, `Skill::make`, `skills/list`, `skills/get`) | `Skill`, `SkillDirectory`, `EmbeddedSkill`, `InlineSkill` |
| `AppResource`, `#[AppMeta]`, `Csp`, `Permissions`, `Library`, `#[RendersApp]`, `x-mcp::app` | `App() AppMeta`, `CSP`, `Permission`, `Library`, `RendersApp() AppLink`, `mcp.App`, `{{ mcpApp }}` |
| `ToolSearch`, `search_tools`, `execute_tools` | `mcp.ToolSearch` |
| `subscriptions/listen` | Acknowledged and closed, as upstream |
| `Mcp-*` header checks, `MirroredParameters` | The same checks, `MirroredParameters`, `MirroredHeaders` |
| `Mcp::web`, `Mcp::local` | `mcp.Web`, `mcp.Local` |
| `Mcp::oauthRoutes`, `OAuthRegisterController`, `AddAuthorizationFramingHeaders` | `mcp.OAuth`, `mcp.DenyFraming`, or laravel-go-passport |
| `mcp:start`, `mcp:inspector`, `make:mcp-server`, `-tool`, `-resource`, `-prompt`, `-app-resource`, `-skill` | The same commands, plus `mcp:list` |
| `Client`, `WebClient`, `Mcp::client`, OAuth client, `Mcp::oAuthRoutesFor`, response cache | The `client` package |
| `Server::tool(...)->assert*` testing | `mcptest` |

Different:

- Servers are struct literals, not classes. Tools, resources and prompts are types with optional methods instead of attributes and properties.
- Schemas come from struct tags (`mcp.SchemaOf[T]`) or a literal map, not the `JsonSchema` builder.
- Progress uses `r.Progress(...)` instead of yielding notifications from a generator.
- Middleware goes to `mcp.Web` as arguments, not `->middleware(...)`.
- A duplicate name, or a name the spec doesn't allow, is a startup error.
- SKILL.md frontmatter is read by a strict YAML subset reader rather than Symfony YAML: anchors, aliases and tags are refused.
- It adds `mcp:list`, cache hints per method, a per-call `AuthorizeTool` hook, optional input schema validation, and `mcptest` assertions for who a call ran as.
