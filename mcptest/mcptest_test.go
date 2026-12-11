package mcptest_test

import (
	"fmt"
	"strconv"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/laraveltest"

	mcp "github.com/reusserdesign/laravel-go-mcp"
	"github.com/reusserdesign/laravel-go-mcp/mcptest"
)

// recorder is a test that records failures instead of failing.
type recorder struct {
	testing.TB
	failures []string
}

func (r *recorder) Helper() {}

func (r *recorder) Errorf(format string, args ...any) {
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
}

func (r *recorder) Error(args ...any) { r.failures = append(r.failures, fmt.Sprint(args...)) }

type user struct {
	ID   int64
	Name string
}

func (u user) AuthIdentifier() string {
	return strconv.FormatInt(u.ID, 10)
}

func (u user) AuthPassword() string {
	return ""
}

func (u user) AuthRememberToken() string {
	return ""
}

type forecastTool struct{}

func (forecastTool) Description() string { return "The forecast." }
func (forecastTool) Handle(r *mcp.Request) (*mcp.Response, error) {
	for day := 1; day <= 3; day++ {
		if err := r.Progress(float64(day), 3, ""); err != nil {
			return nil, err
		}
	}

	return mcp.Structured(map[string]any{
		"location": "Paris",
		"days": []any{
			map[string]any{"day": "Mon", "high": 21, "tags": []any{"sun", "wind"}},
			map[string]any{"day": "Tue", "high": 18, "tags": []any{"rain"}},
		},
		"meta": map[string]any{"units": "celsius"},
	}), nil
}

type cityPrompt struct{}

func (cityPrompt) Description() string { return "Describes a city." }
func (cityPrompt) Arguments() []mcp.Argument {
	return []mcp.Argument{{Name: "city", Required: true}}
}
func (cityPrompt) Complete(argument, value string, context map[string]string) []string {
	if context["country"] == "fr" {
		return mcp.CompleteFrom(value, "Paris", "Lyon")
	}

	return mcp.CompleteFrom(value, "Paris", "Prague", "Tokyo")
}
func (cityPrompt) Handle(r *mcp.Request) (*mcp.Response, error) {
	return mcp.Text("Describe " + r.String("city")), nil
}

type climateResource struct{}

func (climateResource) Description() string { return "Climate." }
func (climateResource) URITemplate() string { return "weather://climate/{city}" }
func (climateResource) Complete(_, value string, _ map[string]string) []string {
	return mcp.CompleteFrom(value, "Oslo", "Osaka")
}
func (climateResource) Handle(r *mcp.Request) (*mcp.Response, error) {
	return mcp.Text(r.String("city")), nil
}

type notesTool struct{}

func (notesTool) Description() string { return "Returns the standup notes inline." }
func (notesTool) Handle(r *mcp.Request) (*mcp.Response, error) {
	plan, err := mcp.Embed(r, climateResource{}, map[string]string{"city": "Oslo"})
	if err != nil {
		return nil, err
	}

	return mcp.Text("Here are the notes.").
		And(plan).
		And(mcp.Text("# Standup").AsResource("file:///notes/standup.md", "text/markdown")), nil
}

type termsPrompt struct{}

func (termsPrompt) Description() string { return "Answers with the booking terms." }
func (termsPrompt) Handle(*mcp.Request) (*mcp.Response, error) {
	return mcp.Text("Answer using the booking terms.").
		And(mcp.Text("Cancellations are free until 48 hours before arrival.").AsResource("file:///hotel/terms.md", "text/markdown")), nil
}

func client(t testing.TB) *mcptest.Client {
	app := laraveltest.New(t, laravel.Options{})

	return mcptest.New(t, app.Context(), &mcp.Server{
		Name:         "Weather",
		Version:      "2.0.0",
		Instructions: "Ask for the forecast.",
		Tools:        []mcp.Tool{forecastTool{}},
		Prompts:      []mcp.Prompt{cityPrompt{}},
		Resources:    []mcp.Resource{climateResource{}},
	})
}

func TestEmbeddedResourcesAreSeen(t *testing.T) {
	app := laraveltest.New(t, laravel.Options{})
	c := mcptest.New(t, app.Context(), &mcp.Server{
		Name:      "Hotel",
		Tools:     []mcp.Tool{notesTool{}},
		Prompts:   []mcp.Prompt{termsPrompt{}},
		Resources: []mcp.Resource{climateResource{}},
	})

	c.Tool(notesTool{}, nil).
		AssertSee("Here are the notes.").
		AssertSee("Oslo").
		AssertSee("# Standup").
		AssertDontSee("file:///notes/standup.md")
	c.Prompt(termsPrompt{}, nil).
		AssertSee("Answer using the booking terms.").
		AssertSee("Cancellations are free until 48 hours before arrival.")
}

func TestCompletionsAreAsserted(t *testing.T) {
	c := client(t)

	c.Completion(cityPrompt{}, "city", "p", nil).
		AssertHasCompletions("Paris").
		AssertCompletionValues("Paris", "Prague").
		AssertCompletionCount(2)
	c.Completion("city", "city", "", map[string]string{"country": "fr"}).AssertCompletionValues("Paris", "Lyon")
	c.Completion(climateResource{}, "city", "os", nil).AssertCompletionValues("Oslo", "Osaka")
	c.Completion("weather://climate/{city}", "city", "osl", nil).AssertCompletionValues("Oslo")

	failing := &recorder{TB: t}
	mcptest.New(failing, laraveltest.New(t, laravel.Options{}).Context(), &mcp.Server{Name: "x", Prompts: []mcp.Prompt{cityPrompt{}}}).
		Completion(cityPrompt{}, "city", "p", nil).
		AssertHasCompletions("Tokyo").
		AssertCompletionValues("Paris").
		AssertCompletionCount(5)
	if len(failing.failures) != 3 {
		t.Errorf("got failures %v", failing.failures)
	}
}

func TestTheServerDescribesItself(t *testing.T) {
	c := client(t)

	if c.Instructions() != "Ask for the forecast." {
		t.Errorf("instructions: %q", c.Instructions())
	}
	if c.ServerInfo()["version"] != "2.0.0" {
		t.Errorf("server info: %v", c.ServerInfo())
	}
	if _, ok := c.Capabilities()["completions"]; !ok {
		t.Errorf("capabilities: %v", c.Capabilities())
	}
}

func TestCallsAssertWhoTheyRanAs(t *testing.T) {
	c := client(t)
	taylor := &user{ID: 7, Name: "Taylor"}

	c.Tool(forecastTool{}, nil).AssertGuest().AssertHasNoErrors()
	c.ActingAs(taylor).Tool(forecastTool{}, nil).AssertAuthenticated().AssertAuthenticatedAs(taylor)

	failing := &recorder{TB: t}
	guest := mcptest.New(failing, laraveltest.New(t, laravel.Options{}).Context(), &mcp.Server{Name: "x", Tools: []mcp.Tool{forecastTool{}}})
	guest.Tool(forecastTool{}, nil).AssertAuthenticated().AssertAuthenticatedAs(taylor)
	guest.ActingAs(taylor).Tool(forecastTool{}, nil).AssertGuest().AssertAuthenticatedAs(&user{ID: 8})
	if len(failing.failures) != 4 {
		t.Errorf("got failures %v", failing.failures)
	}
}

func TestProgressIsCounted(t *testing.T) {
	res := client(t).Tool(forecastTool{}, nil).AssertProgressCount(3)

	if progress := res.Progress(); progress[2]["progress"] != float64(3) {
		t.Errorf("got %v", progress)
	}
}

func TestStructuredContentIsAssertedInDetail(t *testing.T) {
	client(t).Tool(forecastTool{}, nil).
		AssertStructuredContentPaths(map[string]any{"location": "Paris", "days.1.high": 18}).
		AssertStructuredContentPathCanonicalizing("days.0.tags", []any{"wind", "sun"}).
		AssertStructuredContentPathsCanonicalizing(map[string][]any{"days.1.tags": {"rain"}}).
		AssertSimilarStructuredContent(map[string]any{
			"location": "Paris",
			"days": []any{
				map[string]any{"day": "Tue", "high": 18, "tags": []any{"rain"}},
				map[string]any{"day": "Mon", "high": 21, "tags": []any{"wind", "sun"}},
			},
			"meta": map[string]any{"units": "celsius"},
		}).
		AssertStructuredContentFragment(map[string]any{"day": "Tue", "units": "celsius"}).
		AssertStructuredContentFragments(map[string]any{"high": 21}, map[string]any{"location": "Paris"}).
		AssertStructuredContentMissing(map[string]any{"day": "Wed"}).
		AssertStructuredContentMissing(map[string]any{"day": "Mon", "high": 99}).
		AssertStructuredContentMissingExact(map[string]any{"day": "Mon", "high": 18}).
		AssertStructuredContentMissingPaths("days.2", "meta.wind").
		AssertStructuredContentStructure([]any{"location", map[string]any{"days": map[string]any{"*": []any{"day", "high"}}}}).
		AssertExactStructuredContentStructure(map[string]any{
			"location": nil,
			"days":     map[string]any{"*": []string{"day", "high", "tags"}},
			"meta":     []string{"units"},
		}).
		AssertStructuredContentIsArray("days").
		AssertStructuredContentIsObject("").
		AssertStructuredContentIsObject("meta")
}

func TestStructuredContentAssertionsFail(t *testing.T) {
	failing := &recorder{TB: t}
	app := laraveltest.New(t, laravel.Options{})
	mcptest.New(failing, app.Context(), &mcp.Server{Name: "x", Tools: []mcp.Tool{forecastTool{}}}).
		Tool(forecastTool{}, nil).
		AssertStructuredContentPaths(map[string]any{"location": "Lyon"}).
		AssertStructuredContentPathCanonicalizing("days.0.tags", []any{"sun"}).
		AssertSimilarStructuredContent(map[string]any{"location": "Paris"}).
		AssertStructuredContentFragment(map[string]any{"day": "Wed"}).
		AssertStructuredContentMissing(map[string]any{"day": "Mon"}).
		AssertStructuredContentMissingExact(map[string]any{"day": "Mon", "high": 21}).
		AssertStructuredContentMissingPaths("location").
		AssertStructuredContentStructure([]any{"wind"}).
		AssertExactStructuredContentStructure([]any{"location", "days"}).
		AssertStructuredContentIsArray("meta").
		AssertStructuredContentIsObject("days")

	if len(failing.failures) != 11 {
		t.Errorf("got %d failures: %v", len(failing.failures), failing.failures)
	}
}
