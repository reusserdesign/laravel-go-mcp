package mcp

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"html"
	"html/template"
	"slices"
	"strings"

	"go.laravel.com/config"
	"go.laravel.com/view"
	"go.laravel.com/web"
)

// AppExtension is the extension a server with app resources advertises.
const AppExtension = "io.modelcontextprotocol/ui"

// AppMimeType is the MIME type of an MCP App: HTML that hosts render in a
// sandboxed frame.
const AppMimeType = "text/html;profile=mcp-app"

// claudeDomainSuffix ends the sandbox domain Claude serves an app from.
const claudeDomainSuffix = ".claudemcpcontent.com"

//go:embed assets/mcp-app.min.js
var appSDK string

// AppSDK is the JavaScript of the MCP App SDK, which defines
// window.createMcpApp. [App] and the mcpApp view function include it.
func AppSDK() string {
	return appSDK
}

// AppMeta is how a host should render an app: what it may load, which
// browser permissions it needs, and how it's framed.
//
// An app resource is a resource that MCP hosts render as an interactive
// app: HTML in a sandboxed frame that talks to the server through the MCP
// App SDK. A resource is an app resource when it has an App method:
//
//	type DashboardApp struct{}
//
//	func (DashboardApp) Description() string { return "Today's weather, as a dashboard." }
//
//	func (DashboardApp) App() mcp.AppMeta {
//		return mcp.AppMeta{
//			CSP:       mcp.CSP{ConnectDomains: []string{"https://api.weather.example"}},
//			Libraries: []mcp.Library{mcp.Tailwind},
//		}
//	}
//
//	func (DashboardApp) Handle(r *mcp.Request) (*mcp.Response, error) {
//		return mcp.View(r, "mcp.dashboard-app", nil)
//	}
//
// An app resource's URI defaults to ui://resources/{name} and its MIME
// type to [AppMimeType]. Its listing and its contents carry the app's
// settings in _meta.ui, and the server advertises [AppExtension]. A tool
// shows its result in the app with a RendersApp method returning an
// [AppLink].
type AppMeta struct {
	// CSP lists the origins the app may reach beyond its own HTML.
	CSP CSP
	// Permissions are the browser permissions the app asks for.
	Permissions []Permission
	// Domain is the sandbox origin the host serves the app from. It
	// defaults to one Claude derives from the server's URL, unless
	// WithoutDomain is set.
	Domain        string
	WithoutDomain bool
	// PrefersBorder asks the host to draw a border around the app. Nil
	// means true.
	PrefersBorder *bool
	// Libraries are CDN libraries the app's page loads. Their scripts come
	// with [App] and the mcpApp view function, and their origins join
	// CSP.ResourceDomains.
	Libraries []Library
}

// CSP is an app's content security policy: the origins it may connect to,
// load resources from, frame, and use as a base URI.
type CSP struct {
	ConnectDomains  []string
	ResourceDomains []string
	FrameDomains    []string
	BaseURIDomains  []string
}

// Permission is a browser permission an app asks the host for.
type Permission string

const (
	PermissionCamera         Permission = "camera"
	PermissionMicrophone     Permission = "microphone"
	PermissionGeolocation    Permission = "geolocation"
	PermissionClipboardWrite Permission = "clipboardWrite"
)

// Library is a library an app loads from a CDN.
type Library string

const (
	// Tailwind is the Tailwind CSS play CDN, with dark mode following the
	// host's data-theme.
	Tailwind Library = "tailwind"
	// Alpine is Alpine.js, with x-cloak hiding elements until it starts.
	Alpine Library = "alpine"
)

// Domains are the origins the library loads from.
func (l Library) Domains() []string {
	switch l {
	case Tailwind:
		return []string{"https://cdn.tailwindcss.com"}
	case Alpine:
		return []string{"https://cdn.jsdelivr.net"}
	}

	return nil
}

// Scripts are the tags that load the library.
func (l Library) Scripts() []string {
	switch l {
	case Tailwind:
		return []string{
			`<script src="https://cdn.tailwindcss.com"></script>`,
			`<script>tailwind.config = { darkMode: ['selector', '[data-theme="dark"]'] }</script>`,
		}
	case Alpine:
		return []string{
			`<style>[x-cloak] { display: none !important; }</style>`,
			`<script defer src="https://cdn.jsdelivr.net/npm/alpinejs@3/dist/cdn.min.js"></script>`,
		}
	}

	return nil
}

// Visibility is who may call a tool that renders an app: the model, the
// app itself, or both.
type Visibility string

const (
	VisibleToModel Visibility = "model"
	VisibleToApp   Visibility = "app"
)

// AppLink links a tool to the app resource that shows its results, as a
// tool's RendersApp method returns it:
//
//	func (ForecastTool) RendersApp() mcp.AppLink {
//		return mcp.AppLink{Resource: DashboardApp{}}
//	}
type AppLink struct {
	Resource Resource
	// Visibility defaults to both the model and the app.
	Visibility []Visibility
}

func (l AppLink) message() message {
	visibility := l.Visibility
	if len(visibility) == 0 {
		visibility = []Visibility{VisibleToModel, VisibleToApp}
	}

	return message{"resourceUri": resourceURI(l.Resource), "visibility": visibility}
}

// appMeta is the resource's app settings, if it's an app resource.
func appMeta(resource Resource) (AppMeta, bool) {
	app, ok := resource.(interface{ App() AppMeta })
	if !ok {
		return AppMeta{}, false
	}

	return app.App(), true
}

// message is the app's settings as _meta.ui carries them, with the domain
// derived from the server's URL unless the app sets one or opts out.
func (m AppMeta) message(ctx context.Context) message {
	ui := message{}

	csp := message{}
	for key, domains := range map[string][]string{
		"connectDomains":  m.CSP.ConnectDomains,
		"resourceDomains": m.CSP.ResourceDomains,
		"frameDomains":    m.CSP.FrameDomains,
		"baseUriDomains":  m.CSP.BaseURIDomains,
	} {
		if len(domains) > 0 {
			csp[key] = domains
		}
	}
	if len(m.Libraries) > 0 {
		domains := slices.Clone(m.CSP.ResourceDomains)
		for _, library := range m.Libraries {
			for _, domain := range library.Domains() {
				if !slices.Contains(domains, domain) {
					domains = append(domains, domain)
				}
			}
		}
		csp["resourceDomains"] = domains
	}
	if len(csp) > 0 {
		ui["csp"] = csp
	}

	if len(m.Permissions) > 0 {
		permissions := message{}
		for _, permission := range m.Permissions {
			permissions[string(permission)] = message{}
		}
		ui["permissions"] = permissions
	}

	switch {
	case m.Domain != "":
		ui["domain"] = m.Domain
	case !m.WithoutDomain:
		digest := sha256.Sum256([]byte(currentURL(ctx)))
		ui["domain"] = hex.EncodeToString(digest[:])[:32] + claudeDomainSuffix
	}

	ui["prefersBorder"] = m.PrefersBorder == nil || *m.PrefersBorder

	return ui
}

// currentURL is the URL of the HTTP request being served, without its query,
// or the application's URL outside HTTP.
func currentURL(ctx context.Context) string {
	if r, ok := ctx.(*web.Request); ok {
		return r.Root() + r.URL.Path
	}
	if r, ok := ctx.(*Request); ok && r.http != nil {
		return r.http.Root() + r.http.URL.Path
	}

	return strings.TrimRight(config.From(ctx).App.URL, "/")
}

// scripts are the tags an app's page needs: the MCP App SDK, then its
// libraries.
func (m AppMeta) scripts() string {
	tags := []string{"<script>" + appSDK + "</script>"}
	for _, library := range m.Libraries {
		tags = append(tags, library.Scripts()...)
	}

	return strings.Join(tags, "\n")
}

// AppPage is an app's HTML page, as [App] writes it.
type AppPage struct {
	Title string
	// Lang is the page's language. It defaults to en.
	Lang string
	// Head is HTML added to the head, after the SDK and libraries, such as
	// a <script type="module"> that calls createMcpApp.
	Head template.HTML
	// Body is the body's HTML.
	Body template.HTML
	// BodyAttributes are written into the body tag, such as class="p-4".
	BodyAttributes template.HTMLAttr
}

// App is an app resource's page: an HTML document that loads the MCP App
// SDK and the app's libraries, then Head and Body:
//
//	return mcp.App(r, mcp.AppPage{
//		Title: "Weather",
//		Head: `<script type="module">
//			createMcpApp(async (app) => {
//				const result = await app.callServerTool("current-weather", {location: "Paris"});
//				document.getElementById("output").textContent = result.content[0]?.text ?? "";
//			});
//		</script>`,
//		Body: `<p id="output"></p>`,
//	}), nil
func App(r *Request, page AppPage) *Response {
	var b strings.Builder
	b.WriteString("<!DOCTYPE html>\n<html lang=\"" + html.EscapeString(orDefault(page.Lang, "en")) + "\">\n<head>\n")
	b.WriteString("<meta charset=\"utf-8\">\n<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n")
	if page.Title != "" {
		b.WriteString("<title>" + html.EscapeString(page.Title) + "</title>\n")
	}
	b.WriteString(r.app.scripts() + "\n")
	if page.Head != "" {
		b.WriteString(string(page.Head) + "\n")
	}
	b.WriteString("</head>\n<body")
	if page.BodyAttributes != "" {
		b.WriteString(" " + string(page.BodyAttributes))
	}
	b.WriteString(">\n" + string(page.Body) + "\n</body>\n</html>\n")

	return Text(b.String())
}

type appKey struct{}

// View is the application's view name rendered with data, such as an app
// resource's page:
//
//	return mcp.View(r, "mcp.dashboard-app", map[string]any{"title": "Weather"})
//
// In the view, {{ mcpApp }} writes the MCP App SDK and the resource's
// library scripts, for the page's head.
func View(r *Request, name string, data any) (*Response, error) {
	html, err := view.Render(context.WithValue(r, appKey{}, r.app), name, data)
	if err != nil {
		return nil, err
	}

	return Text(string(html)), nil
}

// viewFuncs are the functions the package adds to every view.
func viewFuncs(ctx context.Context) template.FuncMap {
	return template.FuncMap{
		// mcpApp writes the MCP App SDK and the app resource's library
		// scripts.
		"mcpApp": func() template.HTML {
			app, _ := ctx.Value(appKey{}).(AppMeta)

			return template.HTML(app.scripts())
		},
	}
}

// hasApps reports whether any resource is an app resource.
func (s *Server) hasApps() bool {
	for _, resource := range s.Resources {
		if _, ok := appMeta(resource); ok {
			return true
		}
	}

	return false
}
