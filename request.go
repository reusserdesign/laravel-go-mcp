package mcp

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"strconv"
	"strings"

	"go.laravel.com/auth"
	"go.laravel.com/validation"
	"go.laravel.com/web"
)

// Request is a call to a tool, a read of a resource, or a get of a prompt:
// its arguments, and what the client said about itself.
//
// Request is a [context.Context], so pass it to queries and HTTP calls as a
// handler passes its *web.Request. Its context is the HTTP request's on
// Streamable HTTP, and the command's over stdio, and it ends when the client
// cancels the call or goes away.
type Request struct {
	context.Context

	arguments map[string]any
	uri       string
	meta      map[string]any
	http      *web.Request
	notify    func(message) error
	// app is the settings of the app resource being read.
	app AppMeta
	// server is the server answering the request.
	server *Server
}

// NewRequest returns a request with the given arguments, as a test or another
// tool might make one.
func NewRequest(ctx context.Context, arguments map[string]any) *Request {
	if arguments == nil {
		arguments = map[string]any{}
	}

	return &Request{Context: ctx, arguments: arguments, meta: map[string]any{}}
}

// Arguments are every argument, as JSON decodes them.
func (r *Request) Arguments() map[string]any {
	return r.arguments
}

// Get is the argument at a key, in "dot" notation for nested values such as
// address.city or tags.0, or nil.
func (r *Request) Get(key string) any {
	var value any = r.arguments
	for segment := range strings.SplitSeq(key, ".") {
		switch current := value.(type) {
		case map[string]any:
			value = current[segment]
		case []any:
			index, err := strconv.Atoi(segment)
			if err != nil || index < 0 || index >= len(current) {
				return nil
			}
			value = current[index]
		default:
			return nil
		}
	}

	return value
}

// String is a string argument, or "" when it's missing or not a string.
func (r *Request) String(key string) string {
	text, _ := r.Get(key).(string)

	return text
}

// Bind decodes the arguments into a new T, failing with a 422 error the model
// can act on when they don't fit.
func (r *Request) Bind[T any]() (T, error) {
	var target T
	err := r.BindInto(&target)

	return target, err
}

// BindInto decodes the arguments into dst.
func (r *Request) BindInto(dst any) error {
	encoded, err := json.Marshal(r.arguments)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(encoded, dst); err != nil {
		return web.Errorf(http.StatusUnprocessableEntity, "The arguments are invalid: %v.", err)
	}

	return nil
}

// Validate decodes the arguments into a new T and checks them against T's
// Rules method. Failures become a tool error listing every message, so write
// messages that tell the model what to send instead.
func (r *Request) Validate[T any]() (T, error) {
	var target T
	err := r.ValidateInto(&target)

	return target, err
}

// ValidateInto decodes the arguments into dst, a pointer to a struct, and
// checks them against fields, or dst's Rules method when fields are empty:
//
//	var input struct {
//		Location string `json:"location"`
//	}
//	err := r.ValidateInto(&input, rule.Field(&input.Location, rule.Required, rule.Max(100)))
func (r *Request) ValidateInto(dst any, fields ...validation.FieldRules) error {
	if err := r.BindInto(dst); err != nil {
		return err
	}

	failed, err := validation.Validator{}.Validate(r, validation.Input{Target: dst, Data: r.arguments, Fields: fields})
	if err != nil {
		return err
	}
	if len(failed) > 0 {
		return &web.InputError{Fields: failed}
	}

	return nil
}

// URI is the URI of the resource being read. A resource template's variables
// are also arguments.
func (r *Request) URI() string {
	return r.uri
}

// Meta is the request's _meta.
func (r *Request) Meta() map[string]any {
	return r.meta
}

// ProtocolVersion is the protocol version the request was made with, when the
// client sent one.
func (r *Request) ProtocolVersion() string {
	version, _ := r.meta[metaProtocolVersion].(string)

	return version
}

// ClientInfo is the client's name and version, as it reported them. Don't
// rely on them for security.
func (r *Request) ClientInfo() map[string]any {
	info, _ := r.meta[metaClientInfo].(map[string]any)

	return info
}

// ClientSupports reports whether the client declared a capability, in "dot"
// notation such as elicitation.form. A capability declared as an object, even
// an empty one, counts; a boolean flag counts when it's true.
func (r *Request) ClientSupports(capability string) bool {
	value, ok := r.meta[metaClientCapabilities]
	for segment := range strings.SplitSeq(capability, ".") {
		fields, isObject := value.(map[string]any)
		if !ok || !isObject {
			return false
		}
		value, ok = fields[segment]
	}

	switch value := value.(type) {
	case bool:
		return value
	case nil:
		return false
	}

	return ok
}

// ClientSupportsExtension reports whether the client declared an extension,
// such as io.modelcontextprotocol/ui, in its capabilities.
func (r *Request) ClientSupportsExtension(extension string) bool {
	capabilities, _ := r.meta[metaClientCapabilities].(map[string]any)
	extensions, _ := capabilities["extensions"].(map[string]any)
	_, ok := extensions[extension].(map[string]any)

	return ok
}

// HTTP is the HTTP request the call arrived in, or nil over stdio and in
// tests that don't go through HTTP.
func (r *Request) HTTP() *web.Request {
	return r.http
}

// User is the authenticated user: the one the route's authentication
// middleware found, or the one a test acts as. It's nil for a guest, and
// over stdio.
func (r *Request) User[U any]() *U {
	if auth.ID(r) == "" {
		return nil
	}

	return auth.User[U](r)
}

// Authenticated is the authenticated user, or a 401 error when there's none.
func (r *Request) Authenticated[U any]() (*U, error) {
	user := r.User[U]()
	if user == nil {
		return nil, web.Errorf(http.StatusUnauthorized, "You must be signed in to use this.")
	}

	return user, nil
}

// Progress reports progress on a long-running call with
// notifications/progress. On Streamable HTTP, the first notification turns
// the response into an event stream. Progress is only sent when the client
// asked for it with a progress token. Leave total at 0 and message empty to
// send neither.
//
// It fails once the client has gone away, so returning its error stops the
// work.
func (r *Request) Progress(progress, total float64, message string) error {
	token, ok := r.meta["progressToken"]
	if !ok || token == nil {
		return nil
	}

	params := map[string]any{"progressToken": token, "progress": progress}
	if total != 0 {
		params["total"] = total
	}
	if message != "" {
		params["message"] = message
	}

	return r.Notify("notifications/progress", params)
}

// Notify sends a notification related to this call, such as a custom
// processing/step. On Streamable HTTP, the first notification turns the
// response into an event stream.
//
// It fails once the client has gone away, so returning its error stops the
// work.
func (r *Request) Notify(method string, params any) error {
	if r.notify == nil {
		return nil
	}
	if err := r.notify(notificationMessage(method, params)); err != nil {
		return &web.Error{Status: 499, Message: "The client closed the request.", Err: err}
	}

	return nil
}
