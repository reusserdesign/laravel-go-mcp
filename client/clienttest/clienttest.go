// Package clienttest tests code that uses MCP clients, without a network
// or a subprocess.
//
// Serve connects a client to a real *mcp.Server in the same process, and
// records every request the client sends:
//
//	func TestTheAgentAsksForTheWeather(t *testing.T) {
//		app := laraveltest.New(t, bootstrap.Options())
//		server := clienttest.Serve(t, app.Context(), mcpservers.Weather())
//
//		agent.Run(t.Context(), server.Client())
//
//		server.AssertCalledTool("current-weather", map[string]any{"location": "Paris"})
//	}
//
// NewFake scripts a server instead, with canned tools, prompts, and
// resources, and Manager.Fake swaps it in for a named client:
//
//	fake := clienttest.NewFake(t).Tool("current-weather", "Sunny.")
//	manager.Fake("weather", fake.Client())
package clienttest

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	mcp "github.com/reusserdesign/laravel-go-mcp"
	"github.com/reusserdesign/laravel-go-mcp/client"
)

// Request is one message a client sent: a request, or a notification, whose
// ID is nil.
type Request struct {
	Method string
	Params map[string]any
	// Headers are the HTTP headers the request would carry: those it mirrors,
	// such as Mcp-Method and Mcp-Param-*, and MCP-Protocol-Version for a
	// stateless one.
	Headers map[string]string
	ID      any
}

// Arguments are a tools/call's or prompts/get's arguments.
func (r Request) Arguments() map[string]any {
	arguments, _ := r.Params["arguments"].(map[string]any)

	return arguments
}

// Name is the tool or prompt name, or the resource URI, of the request.
func (r Request) Name() string {
	if name, ok := r.Params["name"].(string); ok {
		return name
	}
	uri, _ := r.Params["uri"].(string)

	return uri
}

// Handler answers one JSON-RPC message as a server would: the response, or
// nil for a notification. notify sends a notification before the response.
type Handler func(ctx context.Context, message []byte, notify func(notification []byte) error) []byte

// Transport is an in-memory [client.Transport] that hands each message to a
// handler and records it, with assertions on what the client sent.
type Transport struct {
	t       testing.TB
	ctx     context.Context
	handler Handler

	mu       sync.Mutex
	version  string
	queue    [][]byte
	requests []Request
}

// NewTransport returns a transport answering through handler, which
// receives ctx.
func NewTransport(t testing.TB, ctx context.Context, handler Handler) *Transport {
	return &Transport{t: t, ctx: ctx, handler: handler}
}

// Serve returns a transport answering through server, as Streamable HTTP or
// stdio would. ctx must carry the application, such as a laraveltest
// client's Context(). Serve fails the test when the server couldn't serve,
// such as with two tools by one name.
func Serve(t testing.TB, ctx context.Context, server *mcp.Server) *Transport {
	t.Helper()

	if err := server.Check(); err != nil {
		t.Fatal(err)
	}

	return NewTransport(t, ctx, server.Serve)
}

// Client returns a client reaching the server through the transport.
func (tr *Transport) Client(options ...client.Option) *client.Client {
	return client.New(tr, options...)
}

// Connect drops any messages left from an earlier connection.
func (tr *Transport) Connect(context.Context) error {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.queue = nil

	return nil
}

// Close drops any messages left.
func (tr *Transport) Close() error {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.queue = nil

	return nil
}

// UseProtocol records the protocol version of the requests that follow.
func (tr *Transport) UseProtocol(version string) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.version = version
}

// Identity identifies the transport by its address, so clients of different
// transports never share cached results.
func (tr *Transport) Identity(context.Context) (client.Identity, error) {
	return client.Identity{Server: map[string]any{"driver": "clienttest", "transport": fmt.Sprintf("%p", tr)}}, nil
}

// Send records message and queues the handler's answer.
func (tr *Transport) Send(_ context.Context, message []byte, headers map[string]string) error {
	var frame map[string]any
	if err := json.Unmarshal(message, &frame); err != nil {
		return err
	}

	if method, ok := frame["method"].(string); ok {
		params, _ := frame["params"].(map[string]any)
		recorded := maps.Clone(headers)
		if recorded == nil {
			recorded = map[string]string{}
		}
		tr.mu.Lock()
		if meta, _ := params["_meta"].(map[string]any); meta != nil && tr.version != "" {
			recorded["MCP-Protocol-Version"] = tr.version
		}
		tr.requests = append(tr.requests, Request{Method: method, Params: params, Headers: recorded, ID: frame["id"]})
		tr.mu.Unlock()
	} else {
		// A response to a request the server sent: nothing answers it.
		return nil
	}

	var notes [][]byte
	answer := tr.handler(tr.ctx, message, func(notification []byte) error {
		notes = append(notes, notification)
		return nil
	})

	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.queue = append(tr.queue, notes...)
	if answer != nil {
		tr.queue = append(tr.queue, answer)
	}

	return nil
}

// Receive returns the next queued message.
func (tr *Transport) Receive(context.Context) ([]byte, error) {
	tr.mu.Lock()
	defer tr.mu.Unlock()

	if len(tr.queue) == 0 {
		return nil, &client.ClientError{Message: "No message available from the test transport."}
	}
	message := tr.queue[0]
	tr.queue = tr.queue[1:]

	return message, nil
}

// Requests are the requests and notifications the client sent, in order.
func (tr *Transport) Requests() []Request {
	tr.mu.Lock()
	defer tr.mu.Unlock()

	return slices.Clone(tr.requests)
}

// Sent are the requests with method the client sent, in order.
func (tr *Transport) Sent(method string) []Request {
	var sent []Request
	for _, request := range tr.Requests() {
		if request.Method == method {
			sent = append(sent, request)
		}
	}

	return sent
}

// Reset forgets the recorded requests.
func (tr *Transport) Reset() {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.requests = nil
}

// AssertSent fails the test unless the client sent a request with method.
func (tr *Transport) AssertSent(method string) *Transport {
	tr.t.Helper()

	if len(tr.Sent(method)) == 0 {
		tr.t.Errorf("expected the client to send %s, but it sent %s", method, tr.methods())
	}

	return tr
}

// AssertSentTimes fails the test unless the client sent method times
// times.
func (tr *Transport) AssertSentTimes(method string, times int) *Transport {
	tr.t.Helper()

	if sent := len(tr.Sent(method)); sent != times {
		tr.t.Errorf("expected the client to send %s %d times, but it sent it %d times", method, times, sent)
	}

	return tr
}

// AssertNotSent fails the test if the client sent a request with method.
func (tr *Transport) AssertNotSent(method string) *Transport {
	tr.t.Helper()

	if sent := len(tr.Sent(method)); sent > 0 {
		tr.t.Errorf("expected the client not to send %s, but it sent it %d times", method, sent)
	}

	return tr
}

// AssertNothingSent fails the test if the client sent anything.
func (tr *Transport) AssertNothingSent() *Transport {
	tr.t.Helper()

	if requests := tr.Requests(); len(requests) > 0 {
		tr.t.Errorf("expected the client to send nothing, but it sent %s", tr.methods())
	}

	return tr
}

// AssertCalledTool fails the test unless the client called the tool named
// name with arguments that include every entry of arguments, compared as
// JSON values. Nil arguments match any call of the tool.
func (tr *Transport) AssertCalledTool(name string, arguments map[string]any) *Transport {
	tr.t.Helper()

	calls := tr.toolCalls(name)
	if len(calls) == 0 {
		tr.t.Errorf("expected the client to call the tool %q, but it called %s", name, tr.calledTools())
		return tr
	}
	for _, call := range calls {
		if contains(call.Arguments(), arguments) {
			return tr
		}
	}

	var sent []string
	for _, call := range calls {
		encoded, _ := json.Marshal(call.Arguments(), json.Deterministic(true))
		sent = append(sent, string(encoded))
	}
	expected, _ := json.Marshal(arguments, json.Deterministic(true))
	tr.t.Errorf("expected the client to call the tool %q with %s, but it called it with %s", name, expected, strings.Join(sent, ", "))

	return tr
}

// AssertNotCalledTool fails the test if the client called the tool named
// name.
func (tr *Transport) AssertNotCalledTool(name string) *Transport {
	tr.t.Helper()

	if calls := tr.toolCalls(name); len(calls) > 0 {
		tr.t.Errorf("expected the client not to call the tool %q, but it called it %d times", name, len(calls))
	}

	return tr
}

// AssertHeader fails the test unless the last request with method carried
// the header with value.
func (tr *Transport) AssertHeader(method, header, value string) *Transport {
	tr.t.Helper()

	sent := tr.Sent(method)
	if len(sent) == 0 {
		tr.t.Errorf("expected the client to send %s, but it sent %s", method, tr.methods())
		return tr
	}
	headers := sent[len(sent)-1].Headers
	for name, got := range headers {
		if strings.EqualFold(name, header) {
			if got != value {
				tr.t.Errorf("expected %s to carry %s: %q, but it carried %q", method, header, value, got)
			}
			return tr
		}
	}
	tr.t.Errorf("expected %s to carry %s: %q, but it carried no such header", method, header, value)

	return tr
}

func (tr *Transport) toolCalls(name string) []Request {
	var calls []Request
	for _, request := range tr.Sent("tools/call") {
		if request.Name() == name {
			calls = append(calls, request)
		}
	}

	return calls
}

func (tr *Transport) methods() string {
	var methods []string
	for _, request := range tr.Requests() {
		methods = append(methods, request.Method)
	}
	if len(methods) == 0 {
		return "nothing"
	}

	return strings.Join(methods, ", ")
}

func (tr *Transport) calledTools() string {
	var names []string
	for _, request := range tr.Sent("tools/call") {
		names = append(names, request.Name())
	}
	if len(names) == 0 {
		return "no tools"
	}

	return strings.Join(names, ", ")
}

// contains reports whether got has every entry of want, comparing values as
// JSON so 1 and 1.0 are equal.
func contains(got, want map[string]any) bool {
	for key, expected := range want {
		actual, ok := got[key]
		if !ok || !reflect.DeepEqual(normalize(actual), normalize(expected)) {
			return false
		}
	}

	return true
}

func normalize(value any) any {
	encoded, err := json.Marshal(value)
	if err != nil {
		return value
	}
	var decoded any
	if json.Unmarshal(encoded, &decoded) != nil {
		return value
	}

	return decoded
}
