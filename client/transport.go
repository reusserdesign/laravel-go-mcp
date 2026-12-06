package client

import (
	"context"
	"time"
)

// Transport carries JSON-RPC messages between the client and a server. The
// client sends a request and receives messages until the response to it
// arrives, answering any requests the server sends in between.
//
// The client serializes its use of a transport, so implementations needn't be
// safe for concurrent use. [HTTPTransport] and [StdioTransport] are the
// built-in transports; the clienttest package has in-memory ones.
type Transport interface {
	// Connect readies the transport, such as by starting a process. The client
	// calls it before each handshake, so it must also reset any state of an
	// earlier connection.
	Connect(ctx context.Context) error
	// Send sends one message. headers are the HTTP headers the message
	// mirrors, such as Mcp-Method, for transports that have headers.
	Send(ctx context.Context, message []byte, headers map[string]string) error
	// Receive returns the next message from the server.
	Receive(ctx context.Context) ([]byte, error)
	// Close ends the connection, such as by stopping the process.
	Close() error
}

// ProtocolAware is a [Transport] that adapts to the protocol version a
// request is sent with, as HTTP does with its headers and legacy sessions.
type ProtocolAware interface {
	// UseProtocol sets the version of the messages that follow.
	UseProtocol(version string)
}

// Timeouts is a [Transport] whose wait for a response [WithTimeout] sets.
type Timeouts interface {
	// SetTimeout sets how long to wait for a response. Zero waits as long as
	// the request's context allows.
	SetTimeout(timeout time.Duration)
}

// Identified is a [Transport] that says which server it reaches and as whom,
// which keys the response cache: results a server marks public are shared by
// every client of the same Server identity, and private ones only by clients
// with the same Credentials too.
type Identified interface {
	Identity(ctx context.Context) (Identity, error)
}

// Identity is which server a transport reaches, and as whom.
type Identity struct {
	// Server identifies the server, such as by URL and custom headers.
	Server map[string]any
	// Credentials identifies the authorization context, such as the bearer
	// token.
	Credentials map[string]any
}
