package mcp_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/laraveltest"

	mcp "github.com/reusserdesign/laravel-go-mcp"
)

// makeApp is an application whose base path is a new directory.
func makeApp(t *testing.T) (*laraveltest.Client, string) {
	t.Helper()

	base := t.TempDir()
	app := laraveltest.New(t, laravel.Options{Packages: []laravel.Package{mcp.New()}},
		laraveltest.Env(map[string]string{"APP_BASE_PATH": base}))

	return app, base
}

func read(t *testing.T, path string) string {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}

func assertContains(t *testing.T, text string, wants ...string) {
	t.Helper()

	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
}

func TestMakeServerWritesAServerAndSaysHowToServeIt(t *testing.T) {
	app, base := makeApp(t)

	app.Command("make:mcp-server WeatherServer").
		AssertSuccessful().
		AssertErrorOutputContains("mcp/servers/weather_server.go").
		AssertErrorOutputContains(`mcp.Web("/mcp/weather", servers.WeatherServer())`)

	assertContains(t, read(t, filepath.Join(base, "mcp", "servers", "weather_server.go")),
		"package servers", "func WeatherServer() *mcp.Server", `Name:         "Weather Server"`, `Version:      "0.0.1"`)
}

func TestMakeToolWritesATool(t *testing.T) {
	app, base := makeApp(t)

	app.Command("make:mcp-tool current-weather").AssertSuccessful().AssertErrorOutputContains("mcp/tools/current_weather.go")

	assertContains(t, read(t, filepath.Join(base, "mcp", "tools", "current_weather.go")),
		"package tools", "type CurrentWeather struct{}", "type CurrentWeatherInput struct", "mcp.SchemaOf[CurrentWeatherInput]()", "r.Validate[CurrentWeatherInput]()")
}

func TestMakeResourceAndPromptWriteTheirTypes(t *testing.T) {
	app, base := makeApp(t)

	app.Command("make:mcp-resource WeatherGuidelinesResource").AssertSuccessful()
	app.Command("make:mcp-prompt DescribeWeather").AssertSuccessful()

	assertContains(t, read(t, filepath.Join(base, "mcp", "resources", "weather_guidelines_resource.go")),
		"package resources", "type WeatherGuidelinesResource struct{}", "file://resources/weather-guidelines")
	assertContains(t, read(t, filepath.Join(base, "mcp", "prompts", "describe_weather.go")),
		"package prompts", "func (DescribeWeather) Arguments() []mcp.Argument")
}

func TestMakeAppResourceWritesTheResourceAndItsView(t *testing.T) {
	app, base := makeApp(t)

	app.Command("make:mcp-app-resource DashboardApp").
		AssertSuccessful().
		AssertErrorOutputContains("resources/views/mcp/dashboard-app.html")

	assertContains(t, read(t, filepath.Join(base, "mcp", "resources", "dashboard_app.go")),
		"func (DashboardApp) App() mcp.AppMeta", `mcp.View(r, "mcp.dashboard-app"`)
	assertContains(t, read(t, filepath.Join(base, "resources", "views", "mcp", "dashboard-app.html")),
		"{{ mcpApp }}", "createMcpApp(async (app) =>", "{{ .Title }}")
}

func TestMakeSkillWritesTheSkillAndItsSKILLmd(t *testing.T) {
	app, base := makeApp(t)

	app.Command("make:mcp-skill WeatherReportSkill").
		AssertSuccessful().
		AssertErrorOutputContains("resources/skills/weather-report/SKILL.md")

	assertContains(t, read(t, filepath.Join(base, "mcp", "skills", "weather_report_skill.go")),
		"type WeatherReportSkill struct{}", `return "skills/weather-report"`)
	assertContains(t, read(t, filepath.Join(base, "resources", "skills", "weather-report", "SKILL.md")),
		"name: weather-report\n", "# Weather Report")

	app.Command("make:mcp-skill " + strings.Repeat("a", 65)).AssertFailed().AssertErrorOutputContains("must not be longer than 64 characters")
}

func TestMakeRefusesToOverwriteUnlessForced(t *testing.T) {
	app, base := makeApp(t)
	path := filepath.Join(base, "mcp", "tools", "current_weather.go")

	app.Command("make:mcp-tool CurrentWeather").AssertSuccessful()
	if err := os.WriteFile(path, []byte("package tools // mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	app.Command("make:mcp-tool CurrentWeather").AssertFailed().AssertErrorOutputContains("already exists")
	if read(t, path) != "package tools // mine\n" {
		t.Fatal("the tool was overwritten")
	}

	app.Command("make:mcp-tool --force CurrentWeather").AssertSuccessful()
	assertContains(t, read(t, path), "type CurrentWeather struct{}")
}

func TestMakeRefusesNamesThatArentGoIdentifiers(t *testing.T) {
	app, _ := makeApp(t)

	for _, name := range []string{"1Weather", "bad.name", "WeatherTest", "a/b"} {
		app.Command("make:mcp-tool " + name).AssertFailed()
	}
}

// TestGeneratedCodeBuilds builds every stub in a scratch module that
// starts from this package's own go.mod and go.sum, so it resolves the same
// module versions in a fresh module cache, and replaces this module with
// the working tree.
func TestGeneratedCodeBuilds(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a scratch module")
	}
	app, base := makeApp(t)
	for _, command := range []string{
		"make:mcp-server WeatherServer",
		"make:mcp-tool CurrentWeather",
		"make:mcp-resource WeatherGuidelines",
		"make:mcp-prompt DescribeWeather",
		"make:mcp-app-resource DashboardApp",
		"make:mcp-skill WeatherReport",
	} {
		app.Command(command).AssertSuccessful()
	}

	repo, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	goMod := regexp.MustCompile(`(?m)^module .*$`).ReplaceAllString(read(t, filepath.Join(repo, "go.mod")), "module example.com/app")
	goMod += "\nrequire github.com/reusserdesign/laravel-go-mcp v0.0.0\n\nreplace github.com/reusserdesign/laravel-go-mcp => " + filepath.ToSlash(repo) + "\n"
	if err := os.WriteFile(filepath.Join(base, "go.mod"), []byte(goMod), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "go.sum"), []byte(read(t, filepath.Join(repo, "go.sum"))), 0o644); err != nil {
		t.Fatal(err)
	}
	// The generated server must also compile against the generated
	// primitives.
	if err := os.WriteFile(filepath.Join(base, "mcp", "servers", "all.go"), []byte(`package servers

import (
	mcp "github.com/reusserdesign/laravel-go-mcp"

	"example.com/app/mcp/prompts"
	"example.com/app/mcp/resources"
	"example.com/app/mcp/skills"
	"example.com/app/mcp/tools"
)

// All is every generated primitive on one server.
func All() *mcp.Server {
	server := WeatherServer()
	server.Tools = append(server.Tools, tools.CurrentWeather{})
	server.Resources = append(server.Resources, resources.WeatherGuidelines{}, resources.DashboardApp{})
	server.Prompts = append(server.Prompts, prompts.DescribeWeather{})
	server.Skills = append(server.Skills, skills.WeatherReport{})

	return server
}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	vet := exec.CommandContext(t.Context(), "go", "vet", "./...")
	vet.Dir = base
	vet.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOWORK=off")
	if out, err := vet.CombinedOutput(); err != nil {
		t.Fatalf("the generated code doesn't build: %v\n%s", err, out)
	}
}
