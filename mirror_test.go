package mcp_test

import (
	"strings"
	"testing"

	mcp "github.com/reusserdesign/laravel-go-mcp"
)

type ShipmentTool struct{}

func (ShipmentTool) Description() string { return "Ships an order." }

func (ShipmentTool) Schema() mcp.Schema {
	return mcp.Schema{
		"type": "object",
		"properties": map[string]any{
			"order": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"warehouse": map[string]any{"type": "string", "x-mcp-header": "Warehouse"},
					"priority":  map[string]any{"type": "integer", "x-mcp-header": "Priority"},
				},
			},
			"express": map[string]any{"type": "boolean", "x-mcp-header": "Express"},
		},
	}
}

func (ShipmentTool) Handle(r *mcp.Request) (*mcp.Response, error) {
	return mcp.Text("Shipped from " + r.String("order.warehouse") + "."), nil
}

func shipments() *mcp.Server {
	return &mcp.Server{Name: "Shipments", Tools: []mcp.Tool{ShipmentTool{}}}
}

func TestNestedArgumentsAreMirrored(t *testing.T) {
	arguments := map[string]any{"order": map[string]any{"warehouse": "Zürich", "priority": float64(2)}, "express": true}

	headers, err := mcp.MirroredHeaders(ShipmentTool{}.Schema(), arguments)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, headers, map[string]string{
		"Mcp-Param-Warehouse": "=?base64?WsO8cmljaA==?=",
		"Mcp-Param-Priority":  "2",
		"Mcp-Param-Express":   "true",
	})

	client := appServing(t, mcp.Web("/mcp/shipments", shipments()))
	sender := client.
		WithHeader("Mcp-Protocol-Version", version).
		WithHeader("Mcp-Method", "tools/call").
		WithHeader("Mcp-Name", "shipment")
	for name, value := range headers {
		sender = sender.WithHeader(name, value)
	}
	sender.PostBody("/mcp/shipments", "application/json", body(t, rpc("tools/call", map[string]any{"name": "shipment", "arguments": arguments}))).
		AssertOK().
		AssertJSONPath("result.content.0.text", "Shipped from Zürich.")
}

func TestAMirrorHeaderWithoutItsArgumentIsAMismatch(t *testing.T) {
	client := appServing(t, mcp.Web("/mcp/shipments", shipments()))

	client.
		WithHeader("Mcp-Protocol-Version", version).
		WithHeader("Mcp-Method", "tools/call").
		WithHeader("Mcp-Name", "shipment").
		WithHeader("Mcp-Param-Express", "true").
		PostBody("/mcp/shipments", "application/json", body(t, rpc("tools/call", map[string]any{"name": "shipment", "arguments": map[string]any{}}))).
		AssertBadRequest().
		AssertJSONPath("error.code", -32020).
		AssertJSONPath("error.message", "Header mismatch: the Mcp-Param-Express header is present but the request has no [express] argument")
}

func TestAMirroredArgumentOfTheWrongTypeIsAMismatch(t *testing.T) {
	client := appServing(t, mcp.Web("/mcp/shipments", shipments()))

	client.
		WithHeader("Mcp-Protocol-Version", version).
		WithHeader("Mcp-Method", "tools/call").
		WithHeader("Mcp-Name", "shipment").
		WithHeader("Mcp-Param-Priority", "2.5").
		PostBody("/mcp/shipments", "application/json", body(t, rpc("tools/call", map[string]any{"name": "shipment", "arguments": map[string]any{"order": map[string]any{"priority": 2.5}}}))).
		AssertBadRequest().
		AssertJSONPath("error.message", "Header mismatch: the [order.priority] argument is not a valid integer")
}

func TestHeadersWithControlCharactersAreRefused(t *testing.T) {
	client := newApp(t)

	client.
		WithHeader("Mcp-Protocol-Version", version).
		WithHeader("Mcp-Method", "tools/call").
		WithHeader("Mcp-Name", "current-weather\x7f").
		PostBody("/mcp/weather", "application/json", body(t, rpc("tools/call", map[string]any{"name": "current-weather"}))).
		AssertBadRequest().
		AssertJSONPath("error.message", "Header mismatch: the Mcp-Name header value contains invalid characters")
}

func TestTaskRequestsMirrorTheirTaskIDInMcpName(t *testing.T) {
	client := newApp(t)

	for _, method := range []string{"tasks/get", "tasks/update", "tasks/cancel"} {
		params := map[string]any{"taskId": "task-123"}

		post(t, client, "/mcp/weather", method, "task-123", params).
			AssertNotFound().
			AssertJSONPath("error.code", -32601)

		post(t, client, "/mcp/weather", method, "task-456", params).
			AssertBadRequest().
			AssertJSONPath("error.code", -32020).
			AssertJSONPath("error.message", "Header mismatch: Mcp-Name header value 'task-456' does not match body value 'task-123'")

		post(t, client, "/mcp/weather", method, "", params).
			AssertBadRequest().
			AssertJSONPath("error.code", -32020).
			AssertJSONPath("error.message", "Header mismatch: the Mcp-Name header is missing")
	}
}

func TestLegacyClientsHeadersMustMatchWhenSent(t *testing.T) {
	client := newApp(t)
	request := map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": map[string]any{}}

	client.WithHeader("Mcp-Method", "tools/call").
		PostBody("/mcp/weather", "application/json", body(t, request)).
		AssertBadRequest().
		AssertJSONPath("error.message", "Header mismatch: Mcp-Method header value 'tools/call' does not match body value 'tools/list'")

	client.PostBody("/mcp/weather", "application/json", body(t, request)).AssertOK()

	call := map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": map[string]any{
		"name": "current-weather", "arguments": map[string]any{"location": "Paris"},
	}}

	client.WithHeader("Mcp-Protocol-Version", "2025-11-25").
		WithHeader("Mcp-Method", "tools/call").
		WithHeader("Mcp-Name", "get-forecast").
		PostBody("/mcp/weather", "application/json", body(t, call)).
		AssertBadRequest().
		AssertJSONPath("error.code", -32020).
		AssertJSONPath("error.message", "Header mismatch: Mcp-Name header value 'get-forecast' does not match body value 'current-weather'")

	client.WithHeader("Mcp-Method", "tools/call").
		WithHeader("Mcp-Name", "current-weather").
		PostBody("/mcp/weather", "application/json", body(t, call)).
		AssertOK().
		AssertJSONPath("result.content.0.text", "The weather in Paris is 72°F and sunny.")
}

func TestALegacyRequestWithTheModernVersionHeaderLacksItsMeta(t *testing.T) {
	client := newApp(t)
	request := map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": map[string]any{}}

	client.WithHeader("Mcp-Protocol-Version", version).
		PostBody("/mcp/weather", "application/json", body(t, request)).
		AssertBadRequest().
		AssertJSONPath("error.code", -32602).
		AssertJSONPath("error.message", "Invalid params: the request [_meta] is missing the required [io.modelcontextprotocol/protocolVersion] member.")
}

type misplacedHeaderTool struct{}

func (misplacedHeaderTool) Description() string { return "Has a header inside an array." }
func (misplacedHeaderTool) Handle(*mcp.Request) (*mcp.Response, error) {
	return mcp.Text(""), nil
}

func (misplacedHeaderTool) Schema() mcp.Schema {
	return mcp.Schema{"properties": map[string]any{
		"tags": map[string]any{"type": "array", "items": map[string]any{"type": "string", "x-mcp-header": "Tag"}},
	}}
}

func TestServersRefuseMirrorAnnotationsTheyCantHonor(t *testing.T) {
	for _, schema := range []mcp.Schema{
		misplacedHeaderTool{}.Schema(),
		{"properties": map[string]any{"a": map[string]any{"type": "string", "x-mcp-header": "Bad Name"}}},
		{"properties": map[string]any{"a": map[string]any{"type": "object", "x-mcp-header": "A"}}},
		{"properties": map[string]any{
			"a": map[string]any{"type": "string", "x-mcp-header": "Same"},
			"b": map[string]any{"type": "string", "x-mcp-header": "same"},
		}},
	} {
		if _, err := mcp.MirroredParameters(schema); err == nil {
			t.Errorf("%v was accepted", schema)
		}
	}

	err := (&mcp.Server{Name: "Bad", Tools: []mcp.Tool{misplacedHeaderTool{}}}).Check()
	if err == nil || !strings.Contains(err.Error(), "statically reachable") {
		t.Errorf("got %v", err)
	}
}

func TestHeaderValuesEncodeWhenTheyArentPlainASCII(t *testing.T) {
	for value, want := range map[string]string{
		"us-west1":  "us-west1",
		"Zürich":    "=?base64?WsO8cmljaA==?=",
		" padded":   "=?base64?IHBhZGRlZA==?=",
		"":          "=?base64??=",
		"=?base64?": "=?base64?PT9iYXNlNjQ/?=",
	} {
		if got := mcp.EncodeHeaderValue(value); got != want {
			t.Errorf("%q encoded to %q, want %q", value, got, want)
		}
		if decoded, ok := mcp.DecodeHeaderValue(mcp.EncodeHeaderValue(value)); !ok || decoded != value {
			t.Errorf("%q round-tripped to %q", value, decoded)
		}
	}
}
