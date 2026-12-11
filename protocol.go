package mcp

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
)

// LatestProtocolVersion is the protocol version this package implements in
// full: stateless, with the version and the client's capabilities sent in
// every request's _meta.
const LatestProtocolVersion = "2026-07-28"

// ModernProtocolVersions are the stateless protocol versions a request may
// name in its _meta.
var ModernProtocolVersions = []string{LatestProtocolVersion}

// LegacyProtocolVersions are the earlier versions a client may agree on
// through initialize. Their clients are served without sessions, which those
// versions allow.
var LegacyProtocolVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26"}

// The keys of _meta that the stateless protocol reserves.
const (
	metaProtocolVersion    = "io.modelcontextprotocol/protocolVersion"
	metaClientCapabilities = "io.modelcontextprotocol/clientCapabilities"
	metaClientInfo         = "io.modelcontextprotocol/clientInfo"
	metaServerInfo         = "io.modelcontextprotocol/serverInfo"
	metaSubscriptionID     = "io.modelcontextprotocol/subscriptionId"
)

// JSON-RPC and MCP error codes.
const (
	CodeParseError                      = -32700
	CodeInvalidRequest                  = -32600
	CodeMethodNotFound                  = -32601
	CodeInvalidParams                   = -32602
	CodeInternalError                   = -32603
	CodeHeaderMismatch                  = -32020
	CodeMissingRequiredClientCapability = -32021
	CodeUnsupportedProtocolVersion      = -32022
)

// RPCError is a JSON-RPC error a request ends with instead of a result.
type RPCError struct {
	Code    int
	Message string
	Data    any
}

func (e *RPCError) Error() string {
	return fmt.Sprintf("%s (%d)", e.Message, e.Code)
}

func invalidParams(format string, args ...any) *RPCError {
	return &RPCError{Code: CodeInvalidParams, Message: fmt.Sprintf(format, args...)}
}

func internalError(message string) *RPCError {
	return &RPCError{Code: CodeInternalError, Message: message}
}

func unsupportedVersion(requested string, supported []string) *RPCError {
	return &RPCError{
		Code:    CodeUnsupportedProtocolVersion,
		Message: "Unsupported protocol version",
		Data:    map[string]any{"supported": supported, "requested": requested},
	}
}

var parseError = &RPCError{Code: CodeParseError, Message: "Parse error: Invalid JSON was received by the server."}

// message is one JSON-RPC message as it's written.
type message = map[string]any

// response is the error as a JSON-RPC response to the request with id, which
// a message that couldn't be read doesn't have.
func (e *RPCError) response(id jsontext.Value) message {
	body := message{"code": e.Code, "message": e.Message}
	if e.Data != nil {
		body["data"] = e.Data
	}

	answer := message{"jsonrpc": "2.0", "error": body}
	if len(id) > 0 && id.Kind() != 'n' {
		answer["id"] = id
	}

	return answer
}

func resultMessage(id jsontext.Value, result any) message {
	return message{"jsonrpc": "2.0", "id": id, "result": result}
}

func notificationMessage(method string, params any) message {
	return message{"jsonrpc": "2.0", "method": method, "params": params}
}

// encode writes a message as compact JSON with its keys sorted, so equal
// messages are equal bytes.
func encode(value any) []byte {
	encoded, err := json.Marshal(value, json.Deterministic(true))
	if err != nil {
		encoded, _ = json.Marshal(internalError(err.Error()).response(nil), json.Deterministic(true))
	}

	return encoded
}

// incoming is one message read from a client, checked against the JSON-RPC
// envelope.
type incoming struct {
	// id is nil for a notification.
	id     jsontext.Value
	method string
	params map[string]any
}

// parseIncoming reads a message, or the error to answer it with and the id to
// answer it to.
func parseIncoming(raw jsontext.Value) (incoming, jsontext.Value, *RPCError) {
	var envelope map[string]jsontext.Value
	if raw.Kind() != '{' || json.Unmarshal(raw, &envelope) != nil {
		return incoming{}, nil, &RPCError{Code: CodeInvalidRequest, Message: "Invalid Request: a message must be a JSON object."}
	}

	id, hasID := envelope["id"]
	if hasID && id.Kind() != '"' && id.Kind() != '0' {
		return incoming{}, nil, &RPCError{Code: CodeInvalidRequest, Message: "Invalid Request: the [id] must be a string or a number."}
	}

	var version string
	if json.Unmarshal(envelope["jsonrpc"], &version) != nil || version != "2.0" {
		return incoming{}, id, &RPCError{Code: CodeInvalidRequest, Message: `Invalid Request: the [jsonrpc] member must be "2.0".`}
	}

	var method string
	if envelope["method"].Kind() != '"' || json.Unmarshal(envelope["method"], &method) != nil {
		return incoming{}, id, &RPCError{Code: CodeInvalidRequest, Message: "Invalid Request: the [method] member must be a string."}
	}

	params := map[string]any{}
	switch raw := envelope["params"]; {
	case len(raw) == 0 || raw.Kind() == 'n':
	case raw.Kind() == '{' && json.Unmarshal(raw, &params) == nil:
	default:
		return incoming{}, id, invalidParams("Invalid params: the [params] member must be an object.")
	}

	return incoming{id: id, method: method, params: params}, id, nil
}

func (in incoming) meta() map[string]any {
	meta, _ := in.params["_meta"].(map[string]any)

	return meta
}

// modern reports whether the request speaks the stateless protocol, which
// sends its version and the client's capabilities in _meta rather than once
// through initialize.
func (in incoming) modern() bool {
	meta := in.meta()
	_, version := meta[metaProtocolVersion]
	_, capabilities := meta[metaClientCapabilities]

	return version || capabilities
}

func (in incoming) protocolVersion() string {
	version, _ := in.meta()[metaProtocolVersion].(string)

	return version
}

// headerName is the value Mcp-Name must carry: the tool or prompt name, the
// resource URI, or the task id of a Tasks extension request.
func (in incoming) headerName() (string, bool) {
	var key string
	switch in.method {
	case "tools/call", "prompts/get":
		key = "name"
	case "resources/read":
		key = "uri"
	case "tasks/get", "tasks/update", "tasks/cancel":
		key = "taskId"
	default:
		return "", false
	}
	name, ok := in.params[key].(string)

	return name, ok
}

// checkModern checks a stateless request's version and capabilities.
func (in incoming) checkModern() *RPCError {
	if err := in.checkModernMeta(); err != nil {
		return err
	}
	if version := in.protocolVersion(); !slices.Contains(ModernProtocolVersions, version) {
		return unsupportedVersion(version, ModernProtocolVersions)
	}

	return nil
}

// checkModernMeta checks that a stateless request's _meta has the version
// and the client's capabilities, which a request missing them is invalid
// without, whatever its headers say.
func (in incoming) checkModernMeta() *RPCError {
	meta := in.meta()
	if _, ok := meta[metaProtocolVersion].(string); !ok {
		return invalidParams("Invalid params: the request [_meta] is missing the required [%s] member.", metaProtocolVersion)
	}
	if _, ok := meta[metaClientCapabilities].(map[string]any); !ok {
		return invalidParams("Invalid params: the request [_meta] is missing the required [%s] member.", metaClientCapabilities)
	}

	return nil
}
