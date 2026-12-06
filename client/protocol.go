package client

import (
	"context"
	"encoding/json/v2"
	"errors"
	"maps"
	"math"
	"strings"
	"sync"

	mcp "github.com/reusserdesign/laravel-go-mcp"
)

// request is one JSON-RPC request the client sends.
type request struct {
	method string
	params map[string]any
	// headers are extra headers the request mirrors, such as a tool's
	// Mcp-Param-* headers.
	headers map[string]string
	// uncached skips the response cache.
	uncached bool
}

// connection is what the handshake settled.
type connection struct {
	version    string
	initialize *InitializeResult
	discover   *DiscoverResult
}

func (c *connection) capabilities() map[string]any {
	if c.initialize != nil {
		return c.initialize.Capabilities
	}

	return c.discover.Capabilities
}

func (c *connection) serverInfo() *Implementation {
	if c.initialize != nil {
		info := c.initialize.ServerInfo
		return &info
	}

	return c.discover.ServerInfo
}

func (c *connection) instructions() string {
	if c.initialize != nil {
		return c.initialize.Instructions
	}

	return c.discover.Instructions
}

// protocol negotiates a protocol version with the server and exchanges
// requests over a transport. Requests are serialized.
type protocol struct {
	transport Transport
	info      Implementation
	pinned    string
	cache     *responseCache

	mu         sync.Mutex
	connected  bool
	connecting bool
	nextID     int64
	conn       *connection
}

func newProtocol(transport Transport, info Implementation) *protocol {
	return &protocol{transport: transport, info: info, nextID: 1}
}

func (p *protocol) isConnected() bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.connected
}

func (p *protocol) connection() *connection {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.conn
}

// connect negotiates a protocol version, unless the client is connected.
func (p *protocol) connect(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.connectLocked(ctx)
}

func (p *protocol) connectLocked(ctx context.Context) error {
	if p.connected {
		return nil
	}
	if err := p.transport.Connect(ctx); err != nil {
		return err
	}

	p.connecting = true
	err := p.handshake(ctx)
	p.connecting = false
	if err != nil {
		p.disconnectLocked()
		return err
	}
	p.connected = true

	return nil
}

func (p *protocol) disconnect() error {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.disconnectLocked()
}

func (p *protocol) disconnectLocked() error {
	p.connected = false

	return p.transport.Close()
}

// handshake settles a version: the pinned one, else the one remembered from
// an earlier connection to a legacy server, else by probing.
func (p *protocol) handshake(ctx context.Context) error {
	if p.pinned != "" {
		var conn *connection
		var err error
		if modern(p.pinned) {
			conn, err = p.discover(ctx, p.pinned)
		} else {
			conn, err = p.initialize(ctx, p.pinned, true)
		}
		if err != nil {
			return err
		}
		p.conn = conn

		return nil
	}

	if p.conn != nil && !modern(p.conn.version) {
		conn, err := p.initialize(ctx, p.conn.version, false)
		if err == nil {
			p.conn = conn
			return nil
		}
		if isOAuthError(err) {
			return err
		}
		p.conn = nil
		if err := p.transport.Connect(ctx); err != nil {
			return err
		}
	}

	conn, err := p.probe(ctx)
	if err != nil {
		return err
	}
	p.conn = conn

	return nil
}

// probe asks for server/discover, falling back to initialize when the server
// doesn't know it, or retrying with a version from the server's list when it
// knows it but not the client's version.
func (p *protocol) probe(ctx context.Context) (*connection, error) {
	conn, err := p.discover(ctx, "")
	if err == nil {
		return conn, nil
	}

	var rejection error
	var rpcErr *mcp.RPCError
	var transportErr *TransportError
	switch {
	case errors.As(err, &rpcErr):
		if identifiesModernServer(rpcErr) {
			return p.retryWithMutualVersion(ctx, rpcErr)
		}
		if !identifiesLegacyServer(rpcErr) {
			return nil, err
		}
	case errors.As(err, &transportErr) && !isOAuthError(err):
		rejection = err
	default:
		return nil, err
	}

	if err := p.transport.Connect(ctx); err != nil {
		return nil, err
	}
	conn, err = p.initialize(ctx, legacyFallbackVersion, false)
	if err == nil {
		return conn, nil
	}
	if isOAuthError(err) || rejection == nil {
		return nil, err
	}

	return nil, &ClientError{Message: rejection.Error() + " The legacy handshake also failed: " + err.Error(), Err: err}
}

func (p *protocol) initialize(ctx context.Context, version string, pinned bool) (*connection, error) {
	raw, err := p.attempt(ctx, request{method: "initialize", params: map[string]any{
		"protocolVersion": version,
		"capabilities":    map[string]any{},
		"clientInfo":      p.info.message(),
	}}, version)
	if err != nil {
		return nil, err
	}
	result, err := initializeResultFrom(raw)
	if err != nil {
		return nil, err
	}
	settled := result.ProtocolVersion
	if pinned && settled != version {
		return nil, versionMismatch(settled, version)
	}
	if err := p.notify(ctx, "notifications/initialized", settled); err != nil {
		return nil, err
	}

	return &connection{version: settled, initialize: result}, nil
}

func (p *protocol) discover(ctx context.Context, pinned string) (*connection, error) {
	offered := pinned
	if offered == "" {
		offered = mcp.LatestProtocolVersion
	}
	raw, err := p.attempt(ctx, request{method: "server/discover", params: map[string]any{}}, offered)
	if err != nil {
		return nil, err
	}
	result, err := discoverResultFrom(raw)
	if err != nil {
		return nil, err
	}
	settled, ok := preferredFrom(result.SupportedVersions)
	if !ok {
		return nil, clientErrorf("The server supports protocol versions [%s]. This client supports [%s].",
			strings.Join(result.SupportedVersions, ", "), strings.Join(SupportedProtocolVersions, ", "))
	}
	if pinned != "" && settled != pinned {
		return nil, versionMismatch(settled, pinned)
	}
	if !modern(settled) {
		return p.initialize(ctx, settled, false)
	}

	return &connection{version: settled, discover: result}, nil
}

func (p *protocol) retryWithMutualVersion(ctx context.Context, rpcErr *mcp.RPCError) (*connection, error) {
	data, _ := rpcErr.Data.(map[string]any)
	version, ok := preferredFrom(stringList(data["supported"]))
	if !ok || modern(version) {
		return nil, rpcErr
	}

	return p.initialize(ctx, version, false)
}

func versionMismatch(settled, pinned string) error {
	return clientErrorf("The server settled on protocol version [%s] while [%s] was requested.", settled, pinned)
}

func identifiesModernServer(err *mcp.RPCError) bool {
	switch err.Code {
	case mcp.CodeHeaderMismatch, mcp.CodeMissingRequiredClientCapability, mcp.CodeUnsupportedProtocolVersion:
		return true
	}

	return false
}

func identifiesLegacyServer(err *mcp.RPCError) bool {
	switch err.Code {
	case mcp.CodeParseError, mcp.CodeInvalidRequest, mcp.CodeMethodNotFound:
		return true
	}

	return err.Code <= -32000 && err.Code >= -32099
}

func isOAuthError(err error) bool {
	var oauthErr *OAuthError

	return errors.As(err, &oauthErr)
}

// dispatch sends req, connecting first if need be, and returns its result:
// from the cache when the client has one and the result is fresh.
func (p *protocol) dispatch(ctx context.Context, req request) (map[string]any, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.cache == nil || req.uncached {
		return p.roundTrip(ctx, req)
	}

	return p.cache.remember(ctx, req, p.transport, func() (map[string]any, error) {
		return p.roundTrip(ctx, req)
	})
}

func (p *protocol) roundTrip(ctx context.Context, req request) (map[string]any, error) {
	if !p.connected && !p.connecting {
		if err := p.connectLocked(ctx); err != nil {
			return nil, err
		}
	}

	result, err := p.attempt(ctx, req, p.conn.version)
	var expired *sessionExpiredError
	if errors.As(err, &expired) {
		if err := p.connectLocked(ctx); err != nil {
			return nil, err
		}

		return p.attempt(ctx, req, p.conn.version)
	}

	return result, err
}

// attempt sends req as version, and reads messages until its response,
// answering the server's requests in between.
func (p *protocol) attempt(ctx context.Context, req request, version string) (map[string]any, error) {
	p.useProtocol(version)

	id := p.nextID
	p.nextID++

	params := maps.Clone(req.params)
	if params == nil {
		params = map[string]any{}
	}
	var headers map[string]string
	if modern(version) {
		meta := map[string]any{
			metaProtocolVersion:    version,
			metaClientCapabilities: map[string]any{},
			metaClientInfo:         p.info.message(),
		}
		if own, ok := params["_meta"].(map[string]any); ok {
			maps.Copy(meta, own)
		}
		params["_meta"] = meta

		headers = map[string]string{"Mcp-Method": req.method}
		if name, ok := nameOf(req.method, params); ok {
			headers["Mcp-Name"] = mcp.EncodeHeaderValue(name)
		}
		maps.Copy(headers, req.headers)
	}

	message, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": req.method, "params": params})
	if err != nil {
		return nil, &ClientError{Message: "Unable to encode the request: " + err.Error(), Err: err}
	}

	response, err := p.exchange(ctx, id, message, headers)
	if err != nil {
		if p.connected {
			p.disconnectLocked()
		}

		return nil, err
	}

	if failure, ok := response["error"].(map[string]any); ok {
		return nil, rpcErrorFrom(failure)
	}
	result, _ := response["result"].(map[string]any)
	if result == nil {
		result = map[string]any{}
	}

	return result, nil
}

func (p *protocol) exchange(ctx context.Context, id int64, message []byte, headers map[string]string) (map[string]any, error) {
	if err := p.transport.Send(ctx, message, headers); err != nil {
		return nil, err
	}

	for {
		raw, err := p.transport.Receive(ctx)
		if err != nil {
			return nil, err
		}

		var frame map[string]any
		if err := json.Unmarshal(raw, &frame); err != nil {
			return nil, &ClientError{Message: "Malformed JSON-RPC response from server: " + err.Error(), Err: err}
		}
		if frame["jsonrpc"] != "2.0" {
			return nil, clientErrorf("Invalid JSON-RPC response from server.")
		}

		if _, isMessage := frame["method"]; isMessage {
			if err := p.answerServer(ctx, frame); err != nil {
				return nil, err
			}
			continue
		}

		_, hasError := frame["error"]
		responseID, hasID := frame["id"]
		if !sameID(responseID, id) && (hasID && responseID != nil || !hasError) {
			continue
		}

		_, hasResult := frame["result"]
		if hasResult == hasError {
			return nil, clientErrorf(`Invalid JSON-RPC response: must contain exactly one of "result" or "error".`)
		}
		if _, ok := frame["error"].(map[string]any); hasError && !ok {
			return nil, clientErrorf("Invalid JSON-RPC error payload.")
		}

		return frame, nil
	}
}

// answerServer answers a request the server sends: a ping with an empty
// result, and anything else with method not found. Notifications need no
// answer.
func (p *protocol) answerServer(ctx context.Context, frame map[string]any) error {
	method, _ := frame["method"].(string)
	id, hasID := frame["id"]
	switch id.(type) {
	case string, float64:
	default:
		hasID = false
	}
	if method == "" || !hasID {
		return nil
	}

	answer := map[string]any{"jsonrpc": "2.0", "id": id}
	if method == "ping" {
		answer["result"] = map[string]any{}
	} else {
		answer["error"] = map[string]any{"code": mcp.CodeMethodNotFound, "message": "Method [" + method + "] not supported by this client."}
	}
	encoded, err := json.Marshal(answer)
	if err != nil {
		return err
	}

	return p.transport.Send(ctx, encoded, nil)
}

func (p *protocol) notify(ctx context.Context, method, version string) error {
	p.useProtocol(version)
	encoded, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method})
	if err != nil {
		return err
	}

	return p.transport.Send(ctx, encoded, nil)
}

func (p *protocol) useProtocol(version string) {
	if aware, ok := p.transport.(ProtocolAware); ok {
		aware.UseProtocol(version)
	}
}

func rpcErrorFrom(failure map[string]any) *mcp.RPCError {
	message, ok := failure["message"].(string)
	if !ok {
		message = "Unknown JSON-RPC error."
	}
	code := 0
	if number, ok := failure["code"].(float64); ok && number == math.Trunc(number) {
		code = int(number)
	}

	return &mcp.RPCError{Code: code, Message: message, Data: failure["data"]}
}

func sameID(value any, id int64) bool {
	number, ok := value.(float64)

	return ok && number == float64(id)
}

// nameOf is the value Mcp-Name mirrors: the tool or prompt name, or the
// resource URI.
func nameOf(method string, params map[string]any) (string, bool) {
	var key string
	switch method {
	case "tools/call", "prompts/get":
		key = "name"
	case "resources/read":
		key = "uri"
	default:
		return "", false
	}
	name, ok := params[key].(string)

	return name, ok
}
