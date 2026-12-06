// Command weather is a small Laravel for Go application that serves an MCP
// server at /mcp/weather and over stdio as the weather handle:
//
//	go run ./examples/weather serve
//	go run ./examples/weather mcp:list -v
//	go run ./examples/weather mcp:start weather
//	go run ./examples/weather mcp:inspector weather
package main

import (
	"strings"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"

	mcp "github.com/reusserdesign/laravel-go-mcp"
)

// WeatherInput is what current-weather is called with.
type WeatherInput struct {
	Location string `json:"location" description:"The city, such as Tokyo."`
	Units    string `json:"units,omitzero" enum:"celsius,fahrenheit" default:"celsius"`
}

// Rules checks the input. The model sees each message.
func (in *WeatherInput) Rules() validation.Rules {
	return validation.For(in, rule.Field(&in.Location, rule.Required.Message("Name a location."), rule.Max(100)))
}

// CurrentWeatherTool reports the weather, and shows it in DashboardApp.
type CurrentWeatherTool struct{}

func (CurrentWeatherTool) Description() string { return "Gets the current weather for a location." }
func (CurrentWeatherTool) Schema() mcp.Schema  { return mcp.SchemaOf[WeatherInput]() }
func (CurrentWeatherTool) Annotations() mcp.ToolAnnotations {
	return mcp.ToolAnnotations{ReadOnly: true, OpenWorld: new(false)}
}
func (CurrentWeatherTool) RendersApp() mcp.AppLink { return mcp.AppLink{Resource: DashboardApp{}} }

func (CurrentWeatherTool) Handle(r *mcp.Request) (*mcp.Response, error) {
	input, err := r.Validate[WeatherInput]()
	if err != nil {
		return nil, err
	}

	return mcp.Structured(map[string]any{"location": input.Location, "conditions": "sunny", "units": input.Units}), nil
}

// CityResource is each city's climate, at weather://cities/{city}.
type CityResource struct{}

func (CityResource) Description() string { return "A city's climate." }
func (CityResource) URITemplate() string { return "weather://cities/{city}" }
func (CityResource) Cache() mcp.Cacheable {
	return mcp.CachePublic(time.Hour)
}
func (CityResource) Complete(_, value string, _ map[string]string) []string {
	return mcp.CompleteFrom(value, "Paris", "Tokyo", "Tashkent")
}
func (CityResource) Handle(r *mcp.Request) (*mcp.Response, error) {
	return mcp.Text(strings.ToUpper(r.String("city")[:1]) + r.String("city")[1:] + " is temperate."), nil
}

// DashboardApp shows the weather as an MCP App.
type DashboardApp struct{}

func (DashboardApp) Description() string { return "Today's weather, as a dashboard." }
func (DashboardApp) App() mcp.AppMeta {
	return mcp.AppMeta{Libraries: []mcp.Library{mcp.Tailwind}}
}
func (DashboardApp) Handle(r *mcp.Request) (*mcp.Response, error) {
	return mcp.App(r, mcp.AppPage{
		Title: "Weather",
		Head: `<script type="module">
			createMcpApp(async (app) => {
				app.onToolResult((result) => {
					document.getElementById("conditions").textContent = result.structuredContent?.conditions ?? "";
				});
			});
		</script>`,
		Body: `<p class="p-4 text-lg" id="conditions"></p>`,
	}), nil
}

// DescribeWeatherPrompt asks for the weather in a tone.
type DescribeWeatherPrompt struct{}

func (DescribeWeatherPrompt) Description() string { return "Describes the weather in a tone." }
func (DescribeWeatherPrompt) Arguments() []mcp.Argument {
	return []mcp.Argument{{Name: "tone", Description: "Such as formal or humorous.", Required: true}}
}
func (DescribeWeatherPrompt) Complete(_, value string, _ map[string]string) []string {
	return mcp.CompleteFrom(value, "formal", "humorous", "pirate")
}
func (DescribeWeatherPrompt) Handle(r *mcp.Request) (*mcp.Response, error) {
	return mcp.Many(
		mcp.TextContent("You are a weather assistant. Answer in a "+r.String("tone")+" tone.").AsAssistant(),
		mcp.TextContent("What is the weather like in Paris?"),
	), nil
}

func weather() *mcp.Server {
	return &mcp.Server{
		Name:         "Weather",
		Version:      "1.0.0",
		Instructions: "Call current-weather before answering questions about today's weather.",
		Tools:        []mcp.Tool{CurrentWeatherTool{}},
		Resources:    []mcp.Resource{CityResource{}, DashboardApp{}},
		Prompts:      []mcp.Prompt{DescribeWeatherPrompt{}},
		Skills: []mcp.Skill{mcp.InlineSkill{
			Name:         "weather-report",
			Description:  "Writes a weather report. Use it when asked for a forecast.",
			Instructions: "Call current-weather for each city, then summarize in two sentences.",
		}},
	}
}

func main() {
	laravel.Run(laravel.Options{
		Packages: []laravel.Package{mcp.New(
			mcp.Web("/mcp/weather", weather()),
			mcp.Local("weather", weather()),
		)},
	})
}
