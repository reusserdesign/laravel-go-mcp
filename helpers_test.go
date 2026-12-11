package mcp_test

import (
	"encoding/json/v2"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/laraveltest"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"
	"go.laravel.com/webtest"

	mcp "github.com/reusserdesign/laravel-go-mcp"
)

const (
	version = "2026-07-28"
	token   = "secret-token"
)

func newApp(t testing.TB, with ...laraveltest.Option) *laraveltest.Client {
	t.Helper()

	with = append([]laraveltest.Option{
		laraveltest.Env(map[string]string{"APP_URL": "https://app.example.test", "APP_DEBUG": "false"}),
	}, with...)

	return laraveltest.New(t, laravel.Options{
		Packages: []laravel.Package{mcp.New(
			mcp.Web("/mcp/weather", weather()),
			mcp.Web("/mcp/private", weather(), auth.Via(apiTokens)),
			mcp.Local("weather", weather()),
		)},
	}, with...)
}

// appServing is an application serving only the given options, such as one
// web server under test.
func appServing(t testing.TB, options ...mcp.Option) *laraveltest.Client {
	t.Helper()

	return laraveltest.New(t, laravel.Options{Packages: []laravel.Package{mcp.New(options...)}},
		laraveltest.Env(map[string]string{"APP_URL": "https://app.example.test", "APP_DEBUG": "false"}))
}

// appServingWith is appServing with other test options.
func appServingWith(t testing.TB, with []laraveltest.Option, options ...mcp.Option) *laraveltest.Client {
	t.Helper()

	return laraveltest.New(t, laravel.Options{Packages: []laravel.Package{mcp.New(options...)}}, with...)
}

func weather() *mcp.Server {
	return &mcp.Server{
		Name:         "Weather Server",
		Version:      "1.0.0",
		Instructions: "Call `current-weather` before answering questions about today's weather.",
		Icons:        []mcp.Icon{{Src: "mcp/icon.png", MimeType: "image/png", Sizes: []string{"256x256"}}},
		CacheMethods: map[string]mcp.Cacheable{"tools/list": mcp.CachePublic(30 * time.Second)},
		Tools: []mcp.Tool{
			CurrentWeatherTool{},
			ForecastTool{},
			ImportCitiesTool{},
			BrokenTool{},
			WhoAmITool{},
			SubscriberTool{},
			RegionalAlertsTool{},
			SlowTool{},
		},
		Resources: []mcp.Resource{GuidelinesResource{}, CityResource{}},
		Prompts:   []mcp.Prompt{DescribeWeatherPrompt{}},
	}
}

// rpc is a stateless request body, with the _meta every modern request
// carries.
func rpc(method string, params map[string]any) map[string]any {
	sent := map[string]any{}
	for key, value := range params {
		sent[key] = value
	}
	sent["_meta"] = map[string]any{
		"io.modelcontextprotocol/protocolVersion":    version,
		"io.modelcontextprotocol/clientCapabilities": map[string]any{},
		"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "tests", "version": "1.0.0"},
		"progressToken":                              "progress-1",
	}

	return map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": sent}
}

func body(t testing.TB, value any) []byte {
	t.Helper()

	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}

	return encoded
}

// post sends a stateless request with the headers it mirrors.
func post(t testing.TB, client *laraveltest.Client, path, method, name string, params map[string]any) *webtest.Response {
	t.Helper()

	sender := client.
		WithHeader("Accept", "application/json, text/event-stream").
		WithHeader("Mcp-Protocol-Version", version).
		WithHeader("Mcp-Method", method)
	if name != "" {
		sender = sender.WithHeader("Mcp-Name", name)
	}

	return sender.PostBody(path, "application/json", body(t, rpc(method, params)))
}

// events are the JSON messages of a server-sent event stream.
func events(t testing.TB, res *webtest.Response) []map[string]any {
	t.Helper()

	var messages []map[string]any
	for line := range strings.Lines(res.Body) {
		data, ok := strings.CutPrefix(strings.TrimSpace(line), "data:")
		if !ok {
			continue
		}
		var decoded map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(data)), &decoded); err != nil {
			t.Fatalf("an event isn't JSON: %v\n%s", err, res.Body)
		}
		messages = append(messages, decoded)
	}

	return messages
}

// path is the value at a "dot" path of decoded JSON.
func path(value any, at string) any {
	for segment := range strings.SplitSeq(at, ".") {
		switch current := value.(type) {
		case map[string]any:
			value = current[segment]
		case []any:
			index := 0
			for _, digit := range segment {
				index = index*10 + int(digit-'0')
			}
			if index >= len(current) {
				return nil
			}
			value = current[index]
		default:
			return nil
		}
	}

	return value
}

type User struct {
	ID         int64
	Name       string
	Subscribed bool
}

func (u User) AuthIdentifier() string {
	return strconv.FormatInt(u.ID, 10)
}

func (u User) AuthPassword() string {
	return ""
}

func (u User) AuthRememberToken() string {
	return ""
}

func apiTokens(r *web.Request) (*User, error) {
	if r.BearerToken() != token {
		return nil, nil
	}

	return &User{ID: 7, Name: "Taylor", Subscribed: true}, nil
}

type weatherInput struct {
	Location string `json:"location" description:"The location."`
	Units    string `json:"units,omitzero" enum:"celsius,fahrenheit" default:"celsius"`
}

func (f *weatherInput) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Location, rule.Required.Message(`Name a location, such as "Tokyo".`), rule.Max(100)),
	)
}

type CurrentWeatherTool struct{}

func (CurrentWeatherTool) Description() string {
	return "Fetches the current weather forecast for a specified location."
}

func (CurrentWeatherTool) Schema() mcp.Schema { return mcp.SchemaOf[weatherInput]() }

func (CurrentWeatherTool) Annotations() mcp.ToolAnnotations {
	return mcp.ToolAnnotations{ReadOnly: true, OpenWorld: new(false)}
}

func (CurrentWeatherTool) Handle(r *mcp.Request) (*mcp.Response, error) {
	input, err := r.Validate[weatherInput]()
	if err != nil {
		return nil, err
	}

	return mcp.Text("The weather in " + input.Location + " is 72°F and sunny."), nil
}

type ForecastTool struct{}

func (ForecastTool) Name() string        { return "get-forecast" }
func (ForecastTool) Description() string { return "The forecast for the coming days." }

func (ForecastTool) OutputSchema() mcp.Schema {
	return mcp.Schema{
		"type":       "object",
		"properties": map[string]any{"days": map[string]any{"type": "array", "items": map[string]any{"type": "object"}}},
		"required":   []string{"days"},
	}
}

type day struct {
	Day         string `json:"day"`
	Temperature int    `json:"temperature"`
}

func (ForecastTool) Handle(*mcp.Request) (*mcp.Response, error) {
	return mcp.Structured(map[string]any{"days": []day{{"Monday", 72}, {"Tuesday", 68}}}), nil
}

type ImportCitiesTool struct{}

func (ImportCitiesTool) Description() string { return "Imports cities, reporting progress." }

func (ImportCitiesTool) Handle(r *mcp.Request) (*mcp.Response, error) {
	cities := []string{"Paris", "Tokyo"}
	for i, city := range cities {
		if err := r.Progress(float64(i+1), float64(len(cities)), "Importing "+city+"..."); err != nil {
			return nil, err
		}
	}

	return mcp.Text("All cities imported."), nil
}

type BrokenTool struct{}

func (BrokenTool) Description() string { return "Always fails." }

func (BrokenTool) Handle(r *mcp.Request) (*mcp.Response, error) {
	if r.Get("missing") == true {
		return nil, web.Errorf(http.StatusNotFound, "That city doesn't exist. Call `list-cities` first.")
	}

	return nil, errors.New("database password is hunter2")
}

type WhoAmITool struct{}

func (WhoAmITool) Description() string { return "The signed-in user." }

func (WhoAmITool) Handle(r *mcp.Request) (*mcp.Response, error) {
	user, err := r.Authenticated[User]()
	if err != nil {
		return nil, err
	}

	return mcp.Text("You are " + user.Name + "."), nil
}

type SubscriberTool struct{}

func (SubscriberTool) Description() string { return "Only for subscribers." }

func (SubscriberTool) ShouldRegister(r *mcp.Request) bool {
	user := r.User[User]()

	return user != nil && user.Subscribed
}

func (SubscriberTool) Handle(*mcp.Request) (*mcp.Response, error) {
	return mcp.Text("Premium weather."), nil
}

type RegionalAlertsTool struct{}

func (RegionalAlertsTool) Description() string { return "Weather alerts for a region." }

func (RegionalAlertsTool) Schema() mcp.Schema {
	return mcp.SchemaOf[struct {
		Region string `json:"region" header:"Region"`
	}]()
}

func (RegionalAlertsTool) Handle(r *mcp.Request) (*mcp.Response, error) {
	return mcp.Text("No alerts in " + r.String("region") + "."), nil
}

type SlowTool struct{}

func (SlowTool) Description() string { return "Takes a minute." }

func (SlowTool) Handle(r *mcp.Request) (*mcp.Response, error) {
	select {
	case <-time.After(time.Minute):
		return mcp.Text("Finally."), nil
	case <-r.Done():
		return nil, r.Err()
	}
}

type GuidelinesResource struct{}

func (GuidelinesResource) Description() string { return "How to use the weather tools." }
func (GuidelinesResource) URI() string         { return "weather://resources/guidelines" }
func (GuidelinesResource) MimeType() string    { return "text/markdown" }

func (GuidelinesResource) Handle(*mcp.Request) (*mcp.Response, error) {
	return mcp.Text("# Guidelines"), nil
}

type CityResource struct{}

func (CityResource) Description() string { return "A city's climate." }
func (CityResource) URITemplate() string { return "weather://cities/{city}" }

func (CityResource) Complete(argument, value string, _ map[string]string) []string {
	if argument != "city" {
		return nil
	}

	return slices.DeleteFunc([]string{"paris", "portland", "tokyo"}, func(city string) bool {
		return !strings.HasPrefix(city, value)
	})
}

func (CityResource) Handle(r *mcp.Request) (*mcp.Response, error) {
	city := r.String("city")
	if city == "atlantis" {
		return nil, web.Errorf(http.StatusNotFound, "There's no city named atlantis.")
	}

	return mcp.Text(city + " is temperate."), nil
}

type DescribeWeatherPrompt struct{}

func (DescribeWeatherPrompt) Description() string { return "Describes the weather in a tone." }

func (DescribeWeatherPrompt) Arguments() []mcp.Argument {
	return []mcp.Argument{{Name: "tone", Description: "The tone to use.", Required: true}}
}

func (DescribeWeatherPrompt) Handle(r *mcp.Request) (*mcp.Response, error) {
	var input struct {
		Tone string `json:"tone"`
	}
	if err := r.ValidateInto(&input, rule.Field(&input.Tone, rule.Required, rule.Max(50))); err != nil {
		return nil, err
	}

	return mcp.Many(
		mcp.TextContent("You are a weather assistant. Answer in a "+input.Tone+" tone.").AsAssistant(),
		mcp.TextContent("What is the weather in New York City?"),
	), nil
}
