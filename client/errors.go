package client

import (
	"fmt"
	"net/url"
)

// ClientError is a failure of the MCP client, such as a malformed response or
// a server that speaks no protocol version the client does. Every other error
// type of this package also matches *ClientError with errors.As, as
// exceptions extend ClientException in laravel/mcp. JSON-RPC errors a server
// answers with are *mcp.RPCError instead.
type ClientError struct {
	Message string
	// Err is the underlying error, if any.
	Err error
}

// Error returns the message.
func (e *ClientError) Error() string { return messageOf(e.Message, e.Err) }

// Unwrap returns the underlying error.
func (e *ClientError) Unwrap() error { return e.Err }

// TransportError is a failure to exchange messages with the server, such as
// an HTTP endpoint that rejects the request or redirects it.
type TransportError struct {
	Message string
	// Err is the underlying error, if any.
	Err error
}

// Error returns the message.
func (e *TransportError) Error() string { return messageOf(e.Message, e.Err) }

// Unwrap returns the underlying error.
func (e *TransportError) Unwrap() error { return e.Err }

// As lets a *TransportError match *ClientError.
func (e *TransportError) As(target any) bool {
	return asClientError(target, e.Message, e.Err)
}

// TimeoutError is a server that didn't answer in time. It also matches
// *TransportError and *ClientError.
type TimeoutError struct {
	Message string
	// Err is the underlying error, if any.
	Err error
}

// Error returns the message.
func (e *TimeoutError) Error() string { return messageOf(e.Message, e.Err) }

// Unwrap returns the underlying error.
func (e *TimeoutError) Unwrap() error { return e.Err }

// As lets a *TimeoutError match *TransportError and *ClientError.
func (e *TimeoutError) As(target any) bool {
	if t, ok := target.(**TransportError); ok {
		*t = &TransportError{Message: e.Message, Err: e.Err}
		return true
	}

	return asClientError(target, e.Message, e.Err)
}

// OAuthError is a failure to authorize with the server's authorization
// server, such as a state mismatch or a refused token request. It also
// matches *ClientError.
type OAuthError struct {
	Message string
	// Err is the underlying error, if any.
	Err error
}

// Error returns the message.
func (e *OAuthError) Error() string { return messageOf(e.Message, e.Err) }

// Unwrap returns the underlying error.
func (e *OAuthError) Unwrap() error { return e.Err }

// As lets an *OAuthError match *ClientError.
func (e *OAuthError) As(target any) bool {
	return asClientError(target, e.Message, e.Err)
}

// AuthorizationRequiredError is a server that answered 401 or 403: the client
// needs an access token, or one with more scopes. Challenge carries what the
// WWW-Authenticate header said, such as where the protected resource metadata
// is. It also matches *OAuthError and *ClientError.
type AuthorizationRequiredError struct {
	Message   string
	Challenge Challenge
}

// Error returns the message.
func (e *AuthorizationRequiredError) Error() string {
	if e.Message == "" {
		return "Authorization is required to access the MCP server."
	}

	return e.Message
}

// As lets an *AuthorizationRequiredError match *OAuthError and *ClientError.
func (e *AuthorizationRequiredError) As(target any) bool {
	if t, ok := target.(**OAuthError); ok {
		*t = &OAuthError{Message: e.Error()}
		return true
	}

	return asClientError(target, e.Error(), nil)
}

// ResourceMetadataURL is the protected resource metadata URL the server
// pointed to, if any.
func (e *AuthorizationRequiredError) ResourceMetadataURL() string {
	return e.Challenge.ResourceMetadataURL
}

// Scope is the scope the server asked for, if any.
func (e *AuthorizationRequiredError) Scope() string { return e.Challenge.Scope }

// Query is the resource_metadata and scope the challenge carried, as the
// OAuth connect route accepts them, so an application can send the user there
// to authorize.
func (e *AuthorizationRequiredError) Query() url.Values {
	query := url.Values{}
	if e.Challenge.ResourceMetadataURL != "" {
		query.Set("resource_metadata", e.Challenge.ResourceMetadataURL)
	}
	if e.Challenge.Scope != "" {
		query.Set("scope", e.Challenge.Scope)
	}

	return query
}

// sessionExpiredError is a legacy session the server no longer knows, which
// the client recovers from by connecting again.
type sessionExpiredError struct{ message string }

func (e *sessionExpiredError) Error() string { return e.message }

func (e *sessionExpiredError) As(target any) bool {
	return asClientError(target, e.message, nil)
}

func asClientError(target any, message string, err error) bool {
	if t, ok := target.(**ClientError); ok {
		*t = &ClientError{Message: message, Err: err}
		return true
	}

	return false
}

func messageOf(message string, err error) string {
	switch {
	case message != "":
		return message
	case err != nil:
		return err.Error()
	}

	return "MCP client error"
}

func clientErrorf(format string, args ...any) *ClientError {
	return &ClientError{Message: fmt.Sprintf(format, args...)}
}

func oauthErrorf(format string, args ...any) *OAuthError {
	return &OAuthError{Message: fmt.Sprintf(format, args...)}
}
