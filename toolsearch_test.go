package mcp_test

import (
	"encoding/json/v2"
	"net/http"
	"strings"
	"testing"

	"go.laravel.com/web"

	mcp "github.com/reusserdesign/laravel-go-mcp"
	"github.com/reusserdesign/laravel-go-mcp/mcptest"
)

type CreateInvoiceTool struct{}

func (CreateInvoiceTool) Description() string { return "Creates an invoice for a customer." }
func (CreateInvoiceTool) Schema() mcp.Schema {
	return mcp.SchemaOf[struct {
		Customer string `json:"customer" description:"The customer's email."`
	}]()
}
func (CreateInvoiceTool) Handle(r *mcp.Request) (*mcp.Response, error) {
	return mcp.Text("Invoiced " + r.String("customer") + "."), nil
}

type RefundOrderTool struct{}

func (RefundOrderTool) Description() string { return "Refunds an order." }
func (RefundOrderTool) Annotations() mcp.ToolAnnotations {
	return mcp.ToolAnnotations{Destructive: new(true)}
}
func (RefundOrderTool) Handle(r *mcp.Request) (*mcp.Response, error) {
	if r.String("order") == "" {
		return nil, web.Errorf(http.StatusNotFound, "Name an order.")
	}
	return mcp.Structured(map[string]any{"refunded": r.String("order")}), nil
}

type InvoiceTotalsTool struct{}

func (InvoiceTotalsTool) Description() string { return "Sums amounts." }
func (InvoiceTotalsTool) Handle(*mcp.Request) (*mcp.Response, error) {
	return mcp.Text("0"), nil
}

type AdminAuditTool struct{}

func (AdminAuditTool) Description() string                { return "Audits invoices." }
func (AdminAuditTool) ShouldRegister(r *mcp.Request) bool { return r.User[User]() != nil }
func (AdminAuditTool) Handle(*mcp.Request) (*mcp.Response, error) {
	return mcp.Text("ok"), nil
}

func billing(catalog mcp.ToolSearch) *mcp.Server {
	if catalog.Catalog == nil {
		catalog.Catalog = []mcp.Tool{CreateInvoiceTool{}, RefundOrderTool{}, InvoiceTotalsTool{}, AdminAuditTool{}}
	}

	return &mcp.Server{Name: "Billing", Tools: append([]mcp.Tool{CurrentWeatherTool{}}, catalog.Tools()...)}
}

func searchResult(t *testing.T, res *mcptest.Response) map[string]any {
	t.Helper()

	var decoded map[string]any
	if err := json.Unmarshal([]byte(res.Text()), &decoded); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, res.Text())
	}

	return decoded
}

func names(result map[string]any, key string) []string {
	var found []string
	for _, item := range result[key].([]any) {
		found = append(found, item.(map[string]any)["name"].(string))
	}

	return found
}

func TestToolSearchReplacesTheCatalogWithTwoTools(t *testing.T) {
	tools := testServer(t, billing(mcp.ToolSearch{})).Tools()

	equal(t, tools.Names(), []string{"current-weather", "search_tools", "execute_tools"})
	equal(t, tools.Get("search_tools")["annotations"], map[string]any{"title": "Search Tools", "readOnlyHint": true})
	equal(t, tools.Get("execute_tools")["annotations"], map[string]any{"title": "Execute Tools", "openWorldHint": true})
	equal(t, path(tools.Get("execute_tools"), "inputSchema.properties.calls.maxItems"), float64(10))
}

func TestSearchRanksNamesOverDescriptionsOverSchemas(t *testing.T) {
	client := testServer(t, billing(mcp.ToolSearch{}))

	result := searchResult(t, client.ToolNamed("search_tools", map[string]any{"query": "invoice"}).AssertOK())
	equal(t, names(result, "tools"), []string{"create-invoice", "invoice-totals"})
	equal(t, result["hasMore"], false)

	result = searchResult(t, client.ToolNamed("search_tools", map[string]any{"query": "Invoice Totals"}).AssertOK())
	equal(t, names(result, "tools")[0], "invoice-totals")

	result = searchResult(t, client.ToolNamed("search_tools", map[string]any{"query": "email"}).AssertOK())
	equal(t, names(result, "tools"), []string{"create-invoice"})

	result = searchResult(t, client.ToolNamed("search_tools", map[string]any{}).AssertOK())
	equal(t, names(result, "tools"), []string{"create-invoice", "refund-order", "invoice-totals"})
	equal(t, path(result, "tools.1.annotations"), map[string]any{"destructiveHint": true})

	result = searchResult(t, client.ToolNamed("search_tools", map[string]any{"limit": 1}).AssertOK())
	equal(t, names(result, "tools"), []string{"create-invoice"})
	equal(t, result["hasMore"], true)

	result = searchResult(t, client.ActingAs(taylor(false)).ToolNamed("search_tools", map[string]any{"query": "audit"}).AssertOK())
	equal(t, names(result, "tools"), []string{"admin-audit"})
}

func TestSearchArgumentsAreChecked(t *testing.T) {
	client := testServer(t, billing(mcp.ToolSearch{}))

	client.ToolNamed("search_tools", map[string]any{"limit": 51}).AssertHasErrors("The limit field must be between 1 and 50.")
	client.ToolNamed("search_tools", map[string]any{"limit": "5"}).AssertHasErrors("The limit field must be an integer.")
	client.ToolNamed("search_tools", map[string]any{"query": 5}).AssertHasErrors("The query field must be a string.")
}

func TestExecuteRunsCallsInOrderAndStopsAtTheFirstError(t *testing.T) {
	client := testServer(t, billing(mcp.ToolSearch{}))

	result := searchResult(t, client.ToolNamed("execute_tools", map[string]any{"calls": []any{
		map[string]any{"name": "create-invoice", "arguments": map[string]any{"customer": "a@example.com"}},
		map[string]any{"name": "refund-order", "arguments": map[string]any{"order": "42"}},
	}}).AssertOK())
	equal(t, result["ok"], true)
	equal(t, names(result, "results"), []string{"create-invoice", "refund-order"})
	equal(t, path(result, "results.0.content.0.text"), "Invoiced a@example.com.")
	equal(t, path(result, "results.1.structuredContent"), map[string]any{"refunded": "42"})
	equal(t, path(result, "results.1.content"), []any{})

	result = searchResult(t, client.ToolNamed("execute_tools", map[string]any{"calls": []any{
		map[string]any{"name": "refund-order"},
		map[string]any{"name": "create-invoice", "arguments": map[string]any{"customer": "b@example.com"}},
	}}).AssertHasErrors())
	equal(t, result["ok"], false)
	equal(t, names(result, "results"), []string{"refund-order"})
	equal(t, path(result, "results.0.content.0.text"), "Name an order.")

	for call, message := range map[string]string{
		"unknown":      "Tool [unknown] was not found in the catalog.",
		"admin-audit":  "Tool [admin-audit] is not available.",
		"search_tools": "Tool [search_tools] was not found in the catalog.",
	} {
		result = searchResult(t, client.ToolNamed("execute_tools", map[string]any{"calls": []any{map[string]any{"name": call}}}).AssertHasErrors())
		equal(t, path(result, "results.0.content.0.text"), message)
	}
}

func TestExecuteArgumentsAreChecked(t *testing.T) {
	client := testServer(t, billing(mcp.ToolSearch{MaxToolCalls: 2}))
	call := map[string]any{"name": "create-invoice"}

	for message, arguments := range map[string]any{
		"The calls field is required.":                        map[string]any{},
		"The calls field must be a list.":                     map[string]any{"calls": "all"},
		"The calls field must have at least 1 items.":         map[string]any{"calls": []any{}},
		"The calls field must not have more than 2 items.":    map[string]any{"calls": []any{call, call, call}},
		"The calls.0.name field is required.":                 map[string]any{"calls": []any{map[string]any{}}},
		"The calls.0.arguments field must be an object.":      map[string]any{"calls": []any{map[string]any{"name": "x", "arguments": []any{1}}}},
		"The calls.0 field may only have name and arguments.": map[string]any{"calls": []any{map[string]any{"name": "x", "extra": 1}}},
	} {
		client.ToolNamed("execute_tools", arguments).AssertHasErrors(message)
	}
}

func TestExecutedCallsAreAuthorizedLikeAnyOther(t *testing.T) {
	server := billing(mcp.ToolSearch{})
	server.AuthorizeTool = func(_ *mcp.Request, tool mcp.ToolInfo) error {
		if tool.Name == "refund-order" {
			return web.Errorf(http.StatusForbidden, "Refunds need approval.")
		}
		return nil
	}

	result := searchResult(t, testServer(t, server).ToolNamed("execute_tools", map[string]any{"calls": []any{
		map[string]any{"name": "refund-order", "arguments": map[string]any{"order": "42"}},
	}}).AssertHasErrors())
	equal(t, path(result, "results.0.content.0.text"), "Refunds need approval.")
}

func TestToolSearchOutputIsCapped(t *testing.T) {
	client := testServer(t, billing(mcp.ToolSearch{MaxOutputBytes: 300}))

	result := searchResult(t, client.ToolNamed("search_tools", map[string]any{}).AssertOK())
	equal(t, len(result["tools"].([]any)), 1)
	equal(t, result["hasMore"], true)

	result = searchResult(t, client.ToolNamed("execute_tools", map[string]any{"calls": []any{
		map[string]any{"name": "create-invoice", "arguments": map[string]any{"customer": strings.Repeat("x", 400)}},
	}}).AssertHasErrors())
	equal(t, result["error"], map[string]any{"kind": "OutputLimitExceeded", "message": "The tool output exceeded 300 bytes."})
	equal(t, result["completedToolCalls"], float64(1))
	equal(t, result["attemptedToolCalls"], float64(1))
}

func TestCatalogsRefuseDuplicateNames(t *testing.T) {
	server := billing(mcp.ToolSearch{Catalog: []mcp.Tool{CreateInvoiceTool{}, CreateInvoiceTool{}}})
	if err := server.Check(); err == nil || !strings.Contains(err.Error(), "duplicate tool name [create-invoice]") {
		t.Errorf("got %v", err)
	}

	twice := mcp.ToolSearch{Catalog: []mcp.Tool{CreateInvoiceTool{}}}
	err := (&mcp.Server{Name: "Twice", Tools: append(twice.Tools(), twice.Tools()...)}).Check()
	if err == nil || !strings.Contains(err.Error(), `two tools named "search_tools"`) {
		t.Errorf("got %v", err)
	}
}
