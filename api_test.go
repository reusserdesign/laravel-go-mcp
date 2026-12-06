package mcp_test

import (
	"encoding/json/v2"
	"strings"
	"testing"
	"time"

	mcp "github.com/reusserdesign/laravel-go-mcp"
)

func TestArgumentsAreReadByPath(t *testing.T) {
	r := mcp.NewRequest(t.Context(), map[string]any{
		"location": "Tokyo",
		"stops":    []any{map[string]any{"city": "Kyoto"}},
	})

	equal(t, r.String("location"), "Tokyo")
	equal(t, r.String("missing"), "")
	equal(t, r.Get("stops.0.city"), "Kyoto")
	equal(t, r.Get("stops.1.city"), nil)

	bound, err := r.Bind[struct {
		Stops []struct {
			City string `json:"city"`
		} `json:"stops"`
	}]()
	if err != nil || len(bound.Stops) != 1 || bound.Stops[0].City != "Kyoto" {
		t.Errorf("bound %v, %v", bound, err)
	}
}

func TestVariablesMatchOneSegment(t *testing.T) {
	template, err := mcp.ParseURITemplate("weather://cities/{city}")
	if err != nil {
		t.Fatal(err)
	}

	variables, ok := template.Match("weather://cities/paris")
	equal(t, ok, true)
	equal(t, variables["city"], "paris")
	for _, uri := range []string{"weather://cities/", "weather://cities/paris/today", "weather://towns/paris"} {
		if _, ok := template.Match(uri); ok {
			t.Errorf("%s matched", uri)
		}
	}
}

func TestVariablesStopAtTheNextLiteral(t *testing.T) {
	template, err := mcp.ParseURITemplate("db://{table}.{column}/rows")
	if err != nil {
		t.Fatal(err)
	}

	variables, _ := template.Match("db://users.email/rows")
	equal(t, variables, map[string]string{"table": "users", "column": "email"})
	equal(t, template.Expand(map[string]string{"table": "posts", "column": "id"}), "db://posts.id/rows")
	equal(t, template.Variables(), []string{"table", "column"})

	if _, err := mcp.ParseURITemplate("db://{table"); err == nil {
		t.Error("an unclosed variable parsed")
	}
}

type address struct {
	City string `json:"city"`
}

type signup struct {
	Name     string            `json:"name" min:"1" max:"100" description:"The full name."`
	Tags     []string          `json:"tags,omitzero" max:"5"`
	Age      *int              `json:"age,omitempty" min:"0"`
	Plan     string            `json:"plan,omitzero" enum:"free,pro" default:"free"`
	Born     time.Time         `json:"born,omitzero"`
	Address  address           `json:"address"`
	Labels   map[string]string `json:"labels,omitzero"`
	Internal string            `json:"-"`
}

func TestSchemasComeFromStructTags(t *testing.T) {
	equal(t, plainSchema(t, mcp.SchemaOf[signup]()), map[string]any{
		"type": "object",
		"properties": map[string]any{
			"name":    map[string]any{"type": "string", "minLength": float64(1), "maxLength": float64(100), "description": "The full name."},
			"tags":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "maxItems": float64(5)},
			"age":     map[string]any{"type": "integer", "minimum": float64(0)},
			"plan":    map[string]any{"type": "string", "enum": []any{"free", "pro"}, "default": "free"},
			"born":    map[string]any{"type": "string", "format": "date-time"},
			"address": map[string]any{"type": "object", "properties": map[string]any{"city": map[string]any{"type": "string"}}, "required": []any{"city"}},
			"labels":  map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}},
		},
		"required": []any{"name", "address"},
	})
}

func plainSchema(t *testing.T, schema mcp.Schema) any {
	t.Helper()

	var decoded any
	if err := jsonRoundTrip(body(t, schema), &decoded); err != nil {
		t.Fatal(err)
	}

	return decoded
}

func TestServersRefuseDuplicateNames(t *testing.T) {
	server := &mcp.Server{Name: "Twice", Tools: []mcp.Tool{CurrentWeatherTool{}, CurrentWeatherTool{}}}
	if err := server.Check(); err == nil {
		t.Error("two tools named current-weather passed the check")
	}

	server = &mcp.Server{Name: "Bad", Resources: []mcp.Resource{badTemplate{}}}
	if err := server.Check(); err == nil {
		t.Error("a malformed URI template passed the check")
	}
}

type badTemplate struct{ CityResource }

func (badTemplate) URITemplate() string { return "weather://{city" }

func TestResponsesCarryTheirContent(t *testing.T) {
	res := mcp.Many(mcp.TextContent("Sunny."), mcp.ImageContent([]byte("png"), "image/png")).WithStructuredContent(map[string]any{"ok": true})

	equal(t, res.Text(), "Sunny.")
	equal(t, len(res.Content()), 2)
	equal(t, res.StructuredContent(), map[string]any{"ok": true})
	equal(t, mcp.Error("Nope.").IsError(), true)
}

func jsonRoundTrip(encoded []byte, into any) error {
	return json.Unmarshal(encoded, into)
}

type badAnnotationsResource struct{ annotations mcp.Annotations }

func (badAnnotationsResource) Description() string { return "Badly annotated." }
func (r badAnnotationsResource) Annotations() mcp.Annotations {
	return r.annotations
}
func (badAnnotationsResource) Handle(*mcp.Request) (*mcp.Response, error) {
	return mcp.Text(""), nil
}

func TestServersRefuseAnnotationsOutOfRange(t *testing.T) {
	for _, annotations := range []mcp.Annotations{
		{Priority: new(1.5)},
		{LastModified: "yesterday"},
		{Audience: []mcp.Role{"robot"}},
	} {
		if err := (&mcp.Server{Name: "x", Resources: []mcp.Resource{badAnnotationsResource{annotations}}}).Check(); err == nil {
			t.Errorf("%+v was accepted", annotations)
		}
	}
	good := mcp.Annotations{Priority: new(0.5), LastModified: "2026-01-12T15:00:58Z", Audience: []mcp.Role{mcp.RoleUser}}
	if err := (&mcp.Server{Name: "x", Resources: []mcp.Resource{badAnnotationsResource{good}}}).Check(); err != nil {
		t.Error(err)
	}
}

type spacedTool struct{}

func (spacedTool) Name() string        { return "get weather" }
func (spacedTool) Description() string { return "Has a space in its name." }
func (spacedTool) Handle(*mcp.Request) (*mcp.Response, error) {
	return mcp.Text(""), nil
}

func TestServersRefuseNamesTheSpecDoesnt(t *testing.T) {
	err := (&mcp.Server{Name: "x", Tools: []mcp.Tool{spacedTool{}}}).Check()
	if err == nil || !strings.Contains(err.Error(), `the tool name "get weather"`) {
		t.Errorf("got %v", err)
	}
}
