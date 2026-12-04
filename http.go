package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.laravel.com/config"
	"go.laravel.com/web"
)

// endpoint answers POST requests to one web server's path.
type endpoint struct {
	server *Server
	config Config
}

type bodyKey struct{}

// readMessage prepares an MCP request before authentication and the handler
// see it. It puts application/json first in Accept, so authentication answers
// a guest with a 401 whatever order the client listed its types in, rather
// than redirecting to the login page. It also reads the body itself, so a
// body that isn't JSON gets a JSON-RPC parse error rather than the
// framework's error page, and tool arguments reach tools as sent.
type readMessage struct{}

func (readMessage) Handle(r *web.Request, next web.Next) *web.Response {
	preferJSON(r.Header)

	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return web.Fail(err)
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return rpcResponse(http.StatusBadRequest, (&RPCError{Code: CodeParseError, Message: "Parse error: the request has no body."}).response(nil))
	}
	if !jsontext.Value(raw).IsValid() {
		return rpcResponse(http.StatusBadRequest, parseError.response(nil))
	}

	r.Body = http.NoBody

	return next(r.WithContext(context.WithValue(r.Context(), bodyKey{}, raw)))
}

// preferJSON moves application/json to the front of the Accept header,
// adding it when it's missing.
func preferJSON(header http.Header) {
	accept := []string{"application/json"}
	for _, value := range header.Values("Accept") {
		for item := range strings.SplitSeq(value, ",") {
			item = strings.TrimSpace(item)
			if item != "" && !strings.HasPrefix(strings.ToLower(item), "application/json") {
				accept = append(accept, item)
			}
		}
	}
	header.Set("Accept", strings.Join(accept, ", "))
}

// handle answers one POST to an MCP endpoint.
func (e endpoint) handle(r *web.Request) *web.Response {
	if res := e.checkOrigin(r); res != nil {
		return res
	}

	raw, _ := r.Context().Value(bodyKey{}).([]byte)
	value := jsontext.Value(raw)
	if value.Kind() == '[' {
		return rpcResponse(http.StatusBadRequest, (&RPCError{Code: CodeInvalidRequest, Message: "Invalid Request: batches aren't supported."}).response(nil))
	}
	in, id, rpcErr := parseIncoming(value)
	if rpcErr != nil {
		return rpcResponse(http.StatusBadRequest, rpcErr.response(id))
	}
	if err := e.checkHeaders(in, r); err != nil {
		return rpcResponse(http.StatusBadRequest, err.response(in.id))
	}
	if in.id == nil {
		return web.NoContent().WithStatus(http.StatusAccepted)
	}

	return e.answer(r, in)
}

// answer runs the call and answers with JSON, unless the call sends a
// notification first, in which case it streams every message as server-sent
// events.
func (e endpoint) answer(r *web.Request, in incoming) *web.Response {
	notes := make(chan message, 16)
	done := make(chan message, 1)
	c := call{http: r, notify: func(m message) error {
		select {
		case notes <- m:
			return nil
		case <-r.Done():
			return r.Err()
		}
	}}
	go func() { done <- e.server.handle(r, in, c) }()

	select {
	case first := <-notes:
		return stream(first, notes, done)
	case answer := <-done:
		pending := drain(notes)
		if len(pending) == 0 {
			return rpcResponse(statusFor(answer), answer)
		}

		return web.EventStream{Events: slices.Values(events(append(pending, answer))), WithoutEndEvent: true}.Response()
	}
}

func stream(first message, notes <-chan message, done <-chan message) *web.Response {
	return web.EventStream{WithoutEndEvent: true, Stream: func(send func(web.Event) error) error {
		if err := send(event(first)); err != nil {
			return err
		}
		for {
			select {
			case note := <-notes:
				if err := send(event(note)); err != nil {
					return err
				}
			case answer := <-done:
				for _, each := range events(append(drain(notes), answer)) {
					if err := send(each); err != nil {
						return err
					}
				}

				return nil
			}
		}
	}}.Response()
}

func drain(notes <-chan message) []message {
	var pending []message
	for {
		select {
		case note := <-notes:
			pending = append(pending, note)
		default:
			return pending
		}
	}
}

func events(messages []message) []web.Event {
	all := make([]web.Event, len(messages))
	for i, m := range messages {
		all[i] = event(m)
	}

	return all
}

func event(m message) web.Event {
	return web.Event{Name: "message", Data: encode(m)}
}

// statusFor is the HTTP status of a JSON-RPC response.
func statusFor(answer message) int {
	failure, ok := answer["error"].(message)
	if !ok {
		return http.StatusOK
	}
	switch failure["code"] {
	case CodeMethodNotFound:
		return http.StatusNotFound
	case CodeInternalError:
		return http.StatusInternalServerError
	}

	return http.StatusBadRequest
}

func rpcResponse(status int, answer message) *web.Response {
	return web.Text(string(encode(answer))).
		WithHeader("Content-Type", "application/json").
		WithStatus(status)
}

// checkOrigin refuses requests from web pages on other origins, which DNS
// rebinding could otherwise aim at a local server.
func (e endpoint) checkOrigin(r *web.Request) *web.Response {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return nil
	}

	for _, allowed := range e.config.AllowedOrigins {
		if allowed == "*" || strings.TrimRight(allowed, "/") == origin {
			return nil
		}
	}
	if parsed, err := url.Parse(origin); err == nil && parsed.Hostname() != "" {
		host := parsed.Hostname()
		appHost := ""
		if app, err := url.Parse(config.From(r).App.URL); err == nil {
			appHost = app.Hostname()
		}
		if host == hostWithoutPort(r.Host) || host == appHost {
			return nil
		}
	}

	return rpcResponse(http.StatusForbidden, (&RPCError{
		Code:    CodeInvalidRequest,
		Message: fmt.Sprintf("Forbidden: the origin [%s] isn't allowed.", origin),
	}).response(nil))
}

func hostWithoutPort(host string) string {
	name, _, _ := strings.Cut(host, ":")

	return name
}

// checkHeaders checks the headers a client mirrors from the body, so
// intermediaries that route on them can't be misled.
func (e endpoint) checkHeaders(in incoming, r *web.Request) *RPCError {
	headerVersion := r.Header.Get("Mcp-Protocol-Version")

	if !in.modern() {
		if headerVersion != "" && !slices.Contains(LegacyProtocolVersions, headerVersion) && in.method != "initialize" {
			return unsupportedVersion(headerVersion, LegacyProtocolVersions)
		}

		return nil
	}

	bodyVersion := in.protocolVersion()
	switch {
	case headerVersion == "":
		return mismatch("the MCP-Protocol-Version header is missing")
	case headerVersion != bodyVersion:
		return mismatch(fmt.Sprintf("MCP-Protocol-Version header value '%s' does not match body value '%s'", headerVersion, bodyVersion))
	}

	switch method := r.Header.Get("Mcp-Method"); {
	case method == "":
		return mismatch("the Mcp-Method header is missing")
	case method != in.method:
		return mismatch(fmt.Sprintf("Mcp-Method header value '%s' does not match body value '%s'", method, in.method))
	}

	if name, ok := in.headerName(); ok {
		sent := r.Header.Get("Mcp-Name")
		header, valid := decodeHeader(sent)
		switch {
		case sent == "":
			return mismatch("the Mcp-Name header is missing")
		case !valid:
			return mismatch("the Mcp-Name header is malformed")
		case header != name:
			return mismatch(fmt.Sprintf("Mcp-Name header value '%s' does not match body value '%s'", header, name))
		}
	}

	if in.method == "tools/call" {
		return e.checkArgumentHeaders(in, r)
	}

	return nil
}

func (e endpoint) checkArgumentHeaders(in incoming, r *web.Request) *RPCError {
	name, _ := in.params["name"].(string)
	tool, ok := e.server.tool(name)
	if !ok {
		return nil
	}
	arguments, _ := in.params["arguments"].(map[string]any)

	for _, pair := range toolSchema(tool).headers() {
		header, property := pair[0], pair[1]
		value, present := arguments[property]
		if !present || value == nil {
			continue
		}
		sent := r.Header.Get("Mcp-Param-" + header)
		if sent == "" {
			return mismatch(fmt.Sprintf("the Mcp-Param-%s header is missing", header))
		}
		decoded, valid := decodeHeader(sent)
		if !valid {
			return mismatch(fmt.Sprintf("the Mcp-Param-%s header is malformed", header))
		}
		if !headerMatches(decoded, value) {
			return mismatch(fmt.Sprintf("Mcp-Param-%s header does not match the [%s] argument", header, property))
		}
	}

	return nil
}

func mismatch(detail string) *RPCError {
	return &RPCError{Code: CodeHeaderMismatch, Message: "Header mismatch: " + detail}
}

// decodeHeader reads a header value, decoding the =?base64?…?= form clients
// use for values that aren't plain ASCII. It reports false when the encoding
// is broken.
func decodeHeader(value string) (string, bool) {
	rest, encoded := strings.CutPrefix(value, "=?base64?")
	rest, closed := strings.CutSuffix(rest, "?=")
	if !encoded || !closed {
		return value, true
	}
	decoded, err := base64.StdEncoding.DecodeString(rest)
	if err != nil || !utf8.Valid(decoded) {
		return "", false
	}

	return string(decoded), true
}

func headerMatches(header string, value any) bool {
	switch value := value.(type) {
	case string:
		return header == value
	case bool:
		return header == strconv.FormatBool(value)
	case float64:
		number, err := strconv.ParseFloat(header, 64)
		return err == nil && math.Abs(number-value) < 1e-9
	}

	return false
}

// advertiseProtectedResource tells clients where to authenticate when an
// MCP endpoint answers 401: the protected resource metadata when an
// authorization server is configured, otherwise that a bearer token is
// expected.
type advertiseProtectedResource struct {
	protected bool
}

func (m advertiseProtectedResource) Handle(r *web.Request, next web.Next) *web.Response {
	res := next(r)
	if res.Status != http.StatusUnauthorized || res.Header.Get("WWW-Authenticate") != "" {
		return res
	}

	challenge := `Bearer realm="mcp"`
	if m.protected {
		challenge = fmt.Sprintf(`Bearer resource_metadata="%s"`, appURL(r, metadataPath+r.URL.Path))
	}
	res.Header.Set("WWW-Authenticate", challenge)

	return res
}

const metadataPath = "/.well-known/oauth-protected-resource"

// protectedResourceMetadata answers with the OAuth protected resource
// metadata (RFC 9728) of the MCP endpoint at path, which tells clients where
// to get access tokens for it.
func (e endpoint) protectedResourceMetadata(path string) web.Handler {
	return func(r *web.Request) *web.Response {
		cfg := config.From(r)
		metadata := map[string]any{
			"resource":                 strings.TrimRight(appURL(r, path), "/"),
			"authorization_servers":    e.config.AuthorizationServers,
			"bearer_methods_supported": []string{"header"},
			"resource_name":            cfg.App.Name,
		}
		if len(e.config.Scopes) > 0 {
			metadata["scopes_supported"] = e.config.Scopes
		}

		return rpcResponse(http.StatusOK, metadata)
	}
}
