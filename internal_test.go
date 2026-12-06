package mcp

import (
	"encoding/json/jsontext"
	"net/http"
	"reflect"
	"testing"

	"go.laravel.com/config"
)

func TestCursorsRoundTrip(t *testing.T) {
	if offset, ok := decodeCursor(encodeCursor(15)); !ok || offset != 15 {
		t.Errorf("the cursor decoded to %d, %v", offset, ok)
	}
	if _, ok := decodeCursor("not a cursor"); ok {
		t.Error("garbage decoded as a cursor")
	}
}

func TestListsAreReadFromTheEnvironment(t *testing.T) {
	env := config.NewEnv(map[string]string{
		"MCP_ALLOWED_ORIGINS": "https://a.test, https://b.test",
		"MCP_SCOPES":          "mcp:read mcp:write",
	})

	for name, want := range map[string][]string{
		"MCP_ALLOWED_ORIGINS":       {"https://a.test", "https://b.test"},
		"MCP_AUTHORIZATION_SERVERS": nil,
		"MCP_SCOPES":                {"mcp:read", "mcp:write"},
	} {
		if got := list(env, name); !reflect.DeepEqual(got, want) && len(got)+len(want) > 0 {
			t.Errorf("%s is %q, want %q", name, got, want)
		}
	}
}

type CurrentWeatherTool struct{}

func TestNamesComeFromTheType(t *testing.T) {
	for got, want := range map[string]string{
		typeName(CurrentWeatherTool{}):          "CurrentWeatherTool",
		typeName(&CurrentWeatherTool{}):         "CurrentWeatherTool",
		kebabName("CurrentWeatherTool", "Tool"): "current-weather",
		kebabName("Tool", "Tool"):               "tool",
		kebabName("HTTPStatusCheck", "Tool"):    "http-status-check",
		kebabName("Top10Posts", "Tool"):         "top10-posts",
		headline("CurrentWeatherTool"):          "Current Weather Tool",
	} {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestAMessageMustBeAJSONRPCRequest(t *testing.T) {
	_, _, err := parseIncoming(jsontext.Value(`{"jsonrpc":"1.0","id":1,"method":"ping"}`))
	if err == nil || err.Code != CodeInvalidRequest {
		t.Errorf("a 1.0 message gave %v", err)
	}

	_, id, err := parseIncoming(jsontext.Value(`{"jsonrpc":"2.0","id":7,"method":"x","params":[]}`))
	if err == nil || err.Code != CodeInvalidParams || string(id) != "7" {
		t.Errorf("array params gave %v with id %s", err, id)
	}

	in, _, err := parseIncoming(jsontext.Value(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
	if err != nil || len(in.id) != 0 {
		t.Errorf("a notification gave %v with id %s", err, in.id)
	}
}

func TestAStatelessRequestMustNameASupportedVersion(t *testing.T) {
	in, _, err := parseIncoming(jsontext.Value(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{
		"io.modelcontextprotocol/protocolVersion":"1900-01-01","io.modelcontextprotocol/clientCapabilities":{}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if !in.modern() {
		t.Fatal("the request isn't stateless")
	}

	err = in.checkModern()
	if err == nil || err.Code != CodeUnsupportedProtocolVersion {
		t.Fatalf("got %v", err)
	}
	if requested := err.Data.(map[string]any)["requested"]; requested != "1900-01-01" {
		t.Errorf("requested is %v", requested)
	}
}

func TestErrorsLeaveOutAMissingID(t *testing.T) {
	got := string(encode((&RPCError{Code: CodeParseError, Message: "Parse error"}).response(nil)))
	if want := `{"error":{"code":-32700,"message":"Parse error"},"jsonrpc":"2.0"}`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestHeadersDecodeTheirBase64Form(t *testing.T) {
	for header, want := range map[string]string{
		"get_weather":                     "get_weather",
		"=?base64?SGVsbG8sIOS4lueVjA==?=": "Hello, 世界",
	} {
		if got, ok := DecodeHeaderValue(header); !ok || got != want {
			t.Errorf("%s decoded to %q, %v", header, got, ok)
		}
	}
	if _, ok := DecodeHeaderValue("=?base64?not base64?="); ok {
		t.Error("malformed base64 decoded")
	}
}

func TestJSONComesFirstInAccept(t *testing.T) {
	header := http.Header{"Accept": {"text/event-stream, application/json;q=0.9"}}
	preferJSON(header)
	if got := header.Get("Accept"); got != "application/json, text/event-stream" {
		t.Errorf("got %q", got)
	}

	header = http.Header{}
	preferJSON(header)
	if got := header.Get("Accept"); got != "application/json" {
		t.Errorf("got %q", got)
	}
}

func TestMirroredArgumentsCompareByType(t *testing.T) {
	for _, match := range []struct {
		kind   string
		header string
		value  any
		want   bool
	}{
		{"string", "us-west1", "us-west1", true},
		{"integer", "42", float64(42), true},
		{"number", "42.0", float64(42), true},
		{"boolean", "false", false, true},
		{"integer", "43", float64(42), false},
		{"integer", "42", 42.5, false},
		{"string", "=?base64?5Lit5paH?=", "中文", true},
	} {
		parameter := MirroredParameter{Name: "X", Type: match.kind}
		if got := parameter.Matches(match.header, match.value); got != match.want {
			t.Errorf("%q against %v gave %v", match.header, match.value, got)
		}
	}
}

func TestCapabilitiesAreReadByPath(t *testing.T) {
	r := NewRequest(t.Context(), nil)
	r.meta[metaClientCapabilities] = map[string]any{
		"elicitation":  map[string]any{"form": map[string]any{}},
		"experimental": map[string]any{"flag": false},
	}

	for capability, want := range map[string]bool{
		"elicitation":       true,
		"elicitation.form":  true,
		"elicitation.url":   false,
		"experimental.flag": false,
		"sampling":          false,
	} {
		if got := r.ClientSupports(capability); got != want {
			t.Errorf("%s is %v, want %v", capability, got, want)
		}
	}
}
