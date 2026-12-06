package mcp_test

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"testing/fstest"

	laravel "go.laravel.com"
	"go.laravel.com/laraveltest"

	mcp "github.com/reusserdesign/laravel-go-mcp"
	"github.com/reusserdesign/laravel-go-mcp/mcptest"
)

type DashboardApp struct{}

func (DashboardApp) Description() string { return "Today's weather, as a dashboard." }

func (DashboardApp) App() mcp.AppMeta {
	return mcp.AppMeta{
		CSP:         mcp.CSP{ConnectDomains: []string{"https://api.weather.example"}, ResourceDomains: []string{"https://cdn.jsdelivr.net"}},
		Permissions: []mcp.Permission{mcp.PermissionGeolocation, mcp.PermissionClipboardWrite},
		Libraries:   []mcp.Library{mcp.Tailwind, mcp.Alpine},
	}
}

func (DashboardApp) Handle(r *mcp.Request) (*mcp.Response, error) {
	return mcp.App(r, mcp.AppPage{
		Title:          "Weather <Dashboard>",
		Head:           `<script type="module">createMcpApp(async (app) => {});</script>`,
		Body:           `<p id="output"></p>`,
		BodyAttributes: `class="p-4"`,
	}), nil
}

type BorderlessApp struct{}

func (BorderlessApp) Description() string { return "A framed chart." }
func (BorderlessApp) URI() string         { return "ui://charts/borderless" }

func (BorderlessApp) App() mcp.AppMeta {
	return mcp.AppMeta{Domain: "charts.example", PrefersBorder: new(false)}
}

func (BorderlessApp) Handle(r *mcp.Request) (*mcp.Response, error) {
	return mcp.View(r, "mcp.borderless", map[string]any{"Title": "Chart"})
}

type UndomainedApp struct{}

func (UndomainedApp) Description() string { return "No sandbox domain." }
func (UndomainedApp) App() mcp.AppMeta    { return mcp.AppMeta{WithoutDomain: true} }
func (UndomainedApp) Handle(r *mcp.Request) (*mcp.Response, error) {
	return mcp.App(r, mcp.AppPage{Body: "<p>hi</p>"}), nil
}

type ShowForecastTool struct{}

func (ShowForecastTool) Description() string { return "Shows the forecast in the dashboard." }
func (ShowForecastTool) Meta() map[string]any {
	return map[string]any{"vendor": "acme"}
}
func (ShowForecastTool) RendersApp() mcp.AppLink {
	return mcp.AppLink{Resource: DashboardApp{}, Visibility: []mcp.Visibility{mcp.VisibleToApp}}
}
func (ShowForecastTool) Handle(*mcp.Request) (*mcp.Response, error) {
	return mcp.Structured(map[string]any{"high": 21}), nil
}

type OpenDashboardTool struct{}

func (OpenDashboardTool) Description() string     { return "Opens the dashboard." }
func (OpenDashboardTool) RendersApp() mcp.AppLink { return mcp.AppLink{Resource: DashboardApp{}} }
func (OpenDashboardTool) Handle(*mcp.Request) (*mcp.Response, error) {
	return mcp.Text("Opened."), nil
}

func apps() *mcp.Server {
	return &mcp.Server{
		Name:      "Apps",
		Tools:     []mcp.Tool{ShowForecastTool{}, OpenDashboardTool{}},
		Resources: []mcp.Resource{DashboardApp{}, BorderlessApp{}, UndomainedApp{}, GuidelinesResource{}},
	}
}

func appsClient(t *testing.T) *mcptest.Client {
	t.Helper()

	app := laraveltest.New(t, laravel.Options{
		Packages: []laravel.Package{mcp.New()},
		Views: fstest.MapFS{"mcp/borderless.html": {Data: []byte(
			`<!DOCTYPE html><html><head><title>{{ .Title }}</title>{{ mcpApp }}</head><body>chart</body></html>`,
		)}},
	}, laraveltest.Env(map[string]string{"APP_URL": "https://app.example.test"}))

	return mcptest.New(t, app.Context(), apps())
}

func sandboxDomain(url string) string {
	digest := sha256.Sum256([]byte(url))

	return hex.EncodeToString(digest[:])[:32] + ".claudemcpcontent.com"
}

func TestAppResourcesAreListedWithTheirUISettings(t *testing.T) {
	resources := appsClient(t).Resources()

	dashboard := resources.Get("ui://resources/dashboard-app")
	if dashboard == nil {
		t.Fatalf("the dashboard isn't listed: %v", resources.Names())
	}
	equal(t, dashboard["mimeType"], mcp.AppMimeType)
	equal(t, dashboard["_meta"], map[string]any{"ui": map[string]any{
		"csp": map[string]any{
			"connectDomains":  []any{"https://api.weather.example"},
			"resourceDomains": []any{"https://cdn.jsdelivr.net", "https://cdn.tailwindcss.com"},
		},
		"permissions":   map[string]any{"geolocation": map[string]any{}, "clipboardWrite": map[string]any{}},
		"domain":        sandboxDomain("https://app.example.test"),
		"prefersBorder": true,
	}})

	equal(t, resources.Get("ui://charts/borderless")["_meta"], map[string]any{"ui": map[string]any{"domain": "charts.example", "prefersBorder": false}})
	equal(t, resources.Get("ui://resources/undomained-app")["_meta"], map[string]any{"ui": map[string]any{"prefersBorder": true}})

	guidelines := resources.Get("weather://resources/guidelines")
	if _, ok := guidelines["_meta"]; ok {
		t.Errorf("a plain resource has UI settings: %v", guidelines)
	}
}

func TestServersWithAppsAdvertiseTheExtension(t *testing.T) {
	capabilities := appsClient(t).Request("server/discover", nil).Result()["capabilities"].(map[string]any)

	equal(t, capabilities["extensions"], map[string]any{mcp.AppExtension: map[string]any{}})
}

func TestAppPagesLoadTheSDKAndTheirLibraries(t *testing.T) {
	read := appsClient(t).Resource("ui://resources/dashboard-app").AssertOK()

	contents := read.Result()["contents"].([]any)[0].(map[string]any)
	equal(t, contents["mimeType"], mcp.AppMimeType)
	equal(t, contents["_meta"].(map[string]any)["ui"].(map[string]any)["prefersBorder"], true)

	page := contents["text"].(string)
	for _, want := range []string{
		"<!DOCTYPE html>",
		"<title>Weather &lt;Dashboard&gt;</title>",
		"window.createMcpApp",
		`<script src="https://cdn.tailwindcss.com"></script>`,
		`alpinejs@3`,
		`<script type="module">createMcpApp(async (app) => {});</script>`,
		`<body class="p-4">`,
		`<p id="output"></p>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if strings.Index(page, "window.createMcpApp") > strings.Index(page, `<script type="module">`) {
		t.Error("the SDK loads after the app's script")
	}
}

func TestAppViewsWriteTheSDKWithMcpApp(t *testing.T) {
	page := appsClient(t).Resource("ui://charts/borderless").AssertOK().Text()

	if !strings.Contains(page, "<title>Chart</title>") || !strings.Contains(page, "window.createMcpApp") {
		t.Errorf("the view rendered as:\n%.300s", page)
	}
	if strings.Contains(page, "tailwindcss") {
		t.Error("the view loads a library its app doesn't use")
	}
}

func TestToolsLinkToTheAppThatShowsTheirResults(t *testing.T) {
	tools := appsClient(t).Tools()

	equal(t, tools.Get("show-forecast")["_meta"], map[string]any{
		"vendor": "acme",
		"ui":     map[string]any{"resourceUri": "ui://resources/dashboard-app", "visibility": []any{"app"}},
	})
	equal(t, tools.Get("open-dashboard")["_meta"], map[string]any{
		"ui": map[string]any{"resourceUri": "ui://resources/dashboard-app", "visibility": []any{"model", "app"}},
	})
}

func TestAnAppsSandboxDomainComesFromTheServersURL(t *testing.T) {
	client := appServing(t, mcp.Web("/mcp/apps", apps()))

	res := post(t, client, "/mcp/apps", "resources/list", "", nil).AssertOK()
	res.AssertJSONPath("result.resources.0._meta.ui.domain", sandboxDomain("http://example.com/mcp/apps"))
}
