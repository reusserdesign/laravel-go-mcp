package mcp_test

import (
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"go.laravel.com/web"

	mcp "github.com/reusserdesign/laravel-go-mcp"
	"github.com/reusserdesign/laravel-go-mcp/mcptest"
)

func taylor(subscribed bool) *User {
	return &User{ID: 7, Name: "Taylor", Subscribed: subscribed}
}

func testServer(t *testing.T, server *mcp.Server) *mcptest.Client {
	t.Helper()

	return mcptest.New(t, newApp(t).Context(), server)
}

func equal(t *testing.T, got, want any) {
	t.Helper()

	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v, want %#v", got, want)
	}
}

func TestToolsAnswerWithText(t *testing.T) {
	testServer(t, weather()).
		Tool(CurrentWeatherTool{}, map[string]any{"location": "New York City"}).
		AssertOK().
		AssertSee("The weather in New York City is 72°F and sunny.").
		AssertName("current-weather").
		AssertTitle("Current Weather Tool").
		AssertDescription("Fetches the current weather forecast for a specified location.")
}

func TestValidationFailuresBecomeToolErrors(t *testing.T) {
	testServer(t, weather()).
		Tool(CurrentWeatherTool{}, map[string]any{}).
		AssertHasErrors(`Name a location, such as "Tokyo".`)
}

func TestClientErrorsShowTheirMessageAndOthersStayHidden(t *testing.T) {
	client := testServer(t, weather())

	client.Tool(BrokenTool{}, map[string]any{"missing": true}).
		AssertHasErrors("That city doesn't exist. Call `list-cities` first.")

	client.Tool(BrokenTool{}, map[string]any{}).
		AssertHasErrors("An internal server error occurred.").
		AssertDontSee("hunter2")
}

func TestUnknownToolsAreInvalidParams(t *testing.T) {
	testServer(t, weather()).
		ToolNamed("nope", map[string]any{}).
		AssertErrorCode(mcp.CodeInvalidParams).
		AssertHasErrors("Tool [nope] not found.")
}

func TestStructuredContentIsMirroredAsText(t *testing.T) {
	testServer(t, weather()).
		Tool(ForecastTool{}, map[string]any{}).
		AssertOK().
		AssertStructuredContentCount(2, "days").
		AssertStructuredContentPath("days.0.day", "Monday").
		AssertStructuredContent(map[string]any{"days": []any{map[string]any{"temperature": 68}}}).
		AssertStructuredContentMissingPath("days.2").
		AssertSee(`"Tuesday"`)
}

func TestToolsReportProgress(t *testing.T) {
	testServer(t, weather()).
		Tool(ImportCitiesTool{}, map[string]any{}).
		AssertOK().
		AssertNotificationCount(2).
		AssertSentProgress(1, 2, "Importing Paris...").
		AssertSentProgress(2, 2, "Importing Tokyo...").
		AssertSee("All cities imported.")
}

func TestToolsSeeTheUserTheyActAs(t *testing.T) {
	client := testServer(t, weather())

	client.Tool(WhoAmITool{}, map[string]any{}).AssertHasErrors("You must be signed in")

	client.ActingAs(taylor(true)).
		Tool(WhoAmITool{}, map[string]any{}).
		AssertOK().
		AssertSee("You are Taylor.")
}

func TestToolsAreOnlyOfferedToWhomTheyRegisterFor(t *testing.T) {
	client := testServer(t, weather())

	client.Tools().AssertNotRegistered("subscriber")
	client.ToolNamed("subscriber", map[string]any{}).AssertErrorCode(mcp.CodeInvalidParams)

	client.ActingAs(taylor(true)).Tools().
		AssertRegistered("subscriber").
		AssertRegistered("current-weather").
		AssertRegistered("get-forecast")
}

func TestToolDefinitionsCarrySchemasAndAnnotations(t *testing.T) {
	tools := testServer(t, weather()).Tools()
	current := tools.Get("current-weather")

	equal(t, current["inputSchema"].(map[string]any)["required"], []any{"location"})
	equal(t, current["inputSchema"].(map[string]any)["properties"].(map[string]any)["units"], map[string]any{
		"type": "string", "enum": []any{"celsius", "fahrenheit"}, "default": "celsius",
	})
	equal(t, current["annotations"], map[string]any{"title": "Current Weather Tool", "readOnlyHint": true, "openWorldHint": false})
	equal(t, tools.Get("import-cities")["inputSchema"], map[string]any{"type": "object", "properties": map[string]any{}})
	if _, ok := tools.Get("get-forecast")["outputSchema"].(map[string]any); !ok {
		t.Error("get-forecast has no output schema")
	}
	equal(t, tools.Names()[0], "current-weather")
}

func TestListingsArePaginated(t *testing.T) {
	server := weather()
	server.PageSize = 2
	client := testServer(t, server)

	page := client.Request("tools/list", map[string]any{}).AssertOK()
	equal(t, len(page.Result()["tools"].([]any)), 2)
	cursor := page.Result()["nextCursor"].(string)

	next := client.Request("tools/list", map[string]any{"cursor": cursor})
	equal(t, next.Result()["tools"].([]any)[0].(map[string]any)["name"], "import-cities")

	client.Tools().AssertCount(len(server.Tools) - 1)
	client.Request("tools/list", map[string]any{"cursor": "garbage"}).AssertErrorCode(mcp.CodeInvalidParams)
}

func TestPromptsAnswerWithMessages(t *testing.T) {
	client := testServer(t, weather())

	res := client.Prompt(DescribeWeatherPrompt{}, map[string]any{"tone": "humorous"}).
		AssertOK().
		AssertSee("humorous tone").
		AssertName("describe-weather")
	messages := res.Result()["messages"].([]any)
	equal(t, messages[0].(map[string]any)["role"], "assistant")
	equal(t, messages[1].(map[string]any)["role"], "user")

	client.Prompt(DescribeWeatherPrompt{}, map[string]any{}).AssertErrorCode(mcp.CodeInvalidParams)
	client.Prompts().AssertCount(1).AssertRegistered("describe-weather")
}

func TestResourcesAreReadByURIAndTemplate(t *testing.T) {
	client := testServer(t, weather())

	guidelines := client.Resource("weather://resources/guidelines").
		AssertOK().
		AssertSee("# Guidelines").
		AssertName("guidelines")
	equal(t, guidelines.Result()["contents"].([]any)[0].(map[string]any)["mimeType"], "text/markdown")

	client.Resource("weather://cities/paris").AssertOK().AssertSee("paris is temperate.").AssertName("city")

	client.Resource("weather://cities/atlantis").
		AssertErrorCode(mcp.CodeInvalidParams).
		AssertSee("no city named atlantis")

	client.Resource("weather://nothing").
		AssertErrorCode(mcp.CodeInvalidParams).
		AssertSee("Resource [weather://nothing] not found.")

	client.Resources().AssertCount(1).AssertRegistered("weather://resources/guidelines")

	templates := client.Request("resources/templates/list", map[string]any{}).AssertOK()
	equal(t, templates.Result()["resourceTemplates"].([]any)[0].(map[string]any)["uriTemplate"], "weather://cities/{city}")
}

func TestTemplateVariablesComplete(t *testing.T) {
	res := testServer(t, weather()).Request("completion/complete", map[string]any{
		"ref":      map[string]any{"type": "ref/resource", "uri": "weather://cities/{city}"},
		"argument": map[string]any{"name": "city", "value": "p"},
	}).AssertOK()

	equal(t, res.Result()["completion"].(map[string]any)["values"], []any{"paris", "portland"})
}

func TestEveryResultNamesTheServerAndItsCacheHints(t *testing.T) {
	client := testServer(t, weather())

	tools := client.Request("tools/list", map[string]any{}).Result()
	equal(t, tools["resultType"], "complete")
	equal(t, tools["ttlMs"], float64(30000))
	equal(t, tools["cacheScope"], "public")
	equal(t, tools["_meta"].(map[string]any)["io.modelcontextprotocol/serverInfo"].(map[string]any)["name"], "Weather Server")

	discover := client.Request("server/discover", map[string]any{}).Result()
	equal(t, discover["supportedVersions"], []any{"2026-07-28"})
	equal(t, discover["ttlMs"], float64(0))
	equal(t, discover["cacheScope"], "private")
	equal(t, discover["instructions"], weather().Instructions)
	serverInfo := discover["_meta"].(map[string]any)["io.modelcontextprotocol/serverInfo"].(map[string]any)
	equal(t, serverInfo["icons"].([]any)[0].(map[string]any)["src"], "https://app.example.test/mcp/icon.png")

	call := client.Tool(ForecastTool{}, map[string]any{}).Result()
	if _, ok := call["ttlMs"]; ok {
		t.Error("a tool call carries cache hints")
	}
}

func TestToolCallsAreAuthorizedBeforeTheToolRuns(t *testing.T) {
	var seen []mcp.ToolInfo
	server := weather()
	server.AuthorizeTool = func(r *mcp.Request, tool mcp.ToolInfo) error {
		seen = append(seen, tool)
		if tool.ReadOnly || r.User[User]() != nil {
			return nil
		}

		return web.Errorf(http.StatusForbidden, "%s", fmt.Sprintf("The `%s` tool requires the `mcp:write` scope.", tool.Name))
	}
	client := testServer(t, server)

	client.Tool(CurrentWeatherTool{}, map[string]any{"location": "Oslo"}).AssertOK()

	client.Tool(BrokenTool{}, map[string]any{}).
		AssertHasErrors("The `broken` tool requires the `mcp:write` scope.").
		AssertDontSee("An internal server error occurred.")

	client.ActingAs(taylor(false)).Tool(ForecastTool{}, map[string]any{}).AssertOK()

	equal(t, seen[0], mcp.ToolInfo{
		Name: "current-weather", Title: "Current Weather Tool", ReadOnly: true,
		Annotations: mcp.ToolAnnotations{ReadOnly: true, OpenWorld: new(false)},
	})
}
