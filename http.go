package mcp

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"go.laravel.com/config"
	"go.laravel.com/web"
)

// endpoint answers POST requests to one web server's path.
type endpoint struct {
	server *Server
	config Config
	oauth  *OAuthServer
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

	limit := r.Limits().Body
	if limit <= 0 {
		limit = 2 << 20
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil && web.StatusOf(err) != http.StatusRequestEntityTooLarge {
		return web.Fail(err)
	}
	if err != nil || int64(len(raw)) > limit {
		return rpcResponse(http.StatusRequestEntityTooLarge, (&RPCError{Code: CodeInvalidRequest, Message: "Invalid Request: the request body is too large."}).response(nil))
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
// intermediaries that route on them can't be misled. Legacy clients may leave
// Mcp-Method and Mcp-Name out, but any they send must match.
func (e endpoint) checkHeaders(in incoming, r *web.Request) *RPCError {
	headerVersion := strings.Trim(r.Header.Get("Mcp-Protocol-Version"), " \t")

	if !in.modern() {
		if headerVersion != "" && !slices.Contains(LegacyProtocolVersions, headerVersion) && in.method != "initialize" {
			if slices.Contains(ModernProtocolVersions, headerVersion) {
				return invalidParams("Invalid params: the request [_meta] is missing the required [%s] member.", metaProtocolVersion)
			}
			return unsupportedVersion(headerVersion, LegacyProtocolVersions)
		}
		if err := headerMismatch(r, "Mcp-Method", in.method, false, false); err != nil {
			return err
		}
		if name, ok := in.headerName(); ok {
			return headerMismatch(r, "Mcp-Name", name, false, true)
		}

		return nil
	}

	if err := in.checkModernMeta(); err != nil {
		return err
	}
	if err := headerMismatch(r, "Mcp-Protocol-Version", in.protocolVersion(), true, false); err != nil {
		return err
	}
	if err := headerMismatch(r, "Mcp-Method", in.method, true, false); err != nil {
		return err
	}
	if name, ok := in.headerName(); ok {
		if err := headerMismatch(r, "Mcp-Name", name, true, true); err != nil {
			return err
		}
	}

	if in.method == "tools/call" {
		return e.checkArgumentHeaders(in, r)
	}

	return nil
}

// headerMismatch checks that the header carries the body's value. A
// required header must be sent; an encoded header may use the =?base64?…?=
// form.
func headerMismatch(r *web.Request, header, body string, required, encoded bool) *RPCError {
	sent := strings.Trim(r.Header.Get(header), " \t")
	switch {
	case sent == "" && required:
		return mismatch(fmt.Sprintf("the %s header is missing", header))
	case sent == "":
		return nil
	case !safeHeader(sent):
		return mismatch(fmt.Sprintf("the %s header value contains invalid characters", header))
	}

	value, valid := sent, true
	if encoded {
		value, valid = DecodeHeaderValue(sent)
	}
	switch {
	case !valid:
		return mismatch(fmt.Sprintf("the %s header is malformed", header))
	case value != body:
		return mismatch(fmt.Sprintf("%s header value '%s' does not match body value '%s'", header, value, body))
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
	parameters, err := MirroredParameters(toolSchema(tool).inputSchema())
	if err != nil {
		return internalError(err.Error())
	}

	for _, parameter := range parameters {
		header := parameter.Header()
		sent := strings.Trim(r.Header.Get(header), " \t")
		value, present := parameter.Value(arguments)
		property := strings.Join(parameter.Path, ".")
		switch {
		case !present && sent == "":
			continue
		case !present:
			return mismatch(fmt.Sprintf("the %s header is present but the request has no [%s] argument", header, property))
		case sent == "":
			return mismatch(fmt.Sprintf("the %s header is missing", header))
		case !safeHeader(sent):
			return mismatch(fmt.Sprintf("the %s header value contains invalid characters", header))
		}
		if _, valid := DecodeHeaderValue(sent); !valid {
			return mismatch(fmt.Sprintf("the %s header is malformed", header))
		}
		if _, ok := parameter.Stringify(value); !ok {
			return mismatch(fmt.Sprintf("the [%s] argument is not a valid %s", property, parameter.Type))
		}
		if !parameter.Matches(sent, value) {
			return mismatch(fmt.Sprintf("%s header does not match the [%s] argument", header, property))
		}
	}

	return nil
}

func mismatch(detail string) *RPCError {
	return &RPCError{Code: CodeHeaderMismatch, Message: "Header mismatch: " + detail}
}

// advertiseProtectedResource tells clients where to authenticate when an
// MCP endpoint answers 401: the protected resource metadata when an
// authorization server is configured, otherwise that a bearer token is
// expected.
type advertiseProtectedResource struct {
	protected bool
	scopes    []string
	resolve   func(r *web.Request) string
}

func (m advertiseProtectedResource) Handle(r *web.Request, next web.Next) *web.Response {
	res := next(r)
	if res.Status != http.StatusUnauthorized || res.Header.Get("WWW-Authenticate") != "" {
		return res
	}

	challenge := `Bearer realm="mcp"`
	metadata := ""
	if m.resolve != nil {
		metadata = m.resolve(r)
	}
	if metadata == "" && m.protected {
		metadata = appURL(r, metadataPath+r.URL.Path)
	}
	if metadata != "" {
		challenge = fmt.Sprintf(`Bearer realm="mcp", resource_metadata="%s"`, metadata)
		if len(m.scopes) > 0 {
			challenge += fmt.Sprintf(`, scope="%s"`, strings.Join(m.scopes, " "))
		}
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
		servers := e.config.AuthorizationServers
		if len(servers) == 0 && e.oauth != nil {
			servers = []string{e.oauth.issuer(r)}
		}
		metadata := map[string]any{
			"resource":                 strings.TrimRight(appURL(r, path), "/"),
			"authorization_servers":    servers,
			"bearer_methods_supported": []string{"header"},
			"resource_name":            cfg.App.Name,
		}
		if len(e.config.Scopes) > 0 {
			metadata["scopes_supported"] = e.config.Scopes
		}

		return rpcResponse(http.StatusOK, metadata)
	}
}
