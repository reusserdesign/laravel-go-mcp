package client_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	mcp "github.com/reusserdesign/laravel-go-mcp"
	"github.com/reusserdesign/laravel-go-mcp/client"
)

func TestItProbesDiscoveryAndStaysModernAgainstAModernServer(t *testing.T) {
	c, transport := served(t)
	ctx := context.Background()

	version, err := c.ProtocolVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if version != latest {
		t.Fatalf("expected %s, got %s", latest, version)
	}
	if c.DiscoverResult() == nil || c.InitializeResult() != nil {
		t.Fatal("expected a discover result and no initialize result")
	}
	info, _ := c.ServerInfo(ctx)
	if info == nil || info.Name != "Weather Server" || info.Version != "1.0.0" {
		t.Fatalf("unexpected server info %+v", info)
	}
	instructions, _ := c.Instructions(ctx)
	if instructions != "Call current-weather first." {
		t.Fatalf("unexpected instructions %q", instructions)
	}
	capabilities, _ := c.Capabilities(ctx)
	if _, ok := capabilities["tools"]; !ok {
		t.Fatalf("expected tool capabilities, got %v", capabilities)
	}

	transport.AssertSentTimes("server/discover", 1).AssertNotSent("initialize").AssertNotSent("notifications/initialized")
}

func TestEveryModernRequestCarriesTheProtocolMetadata(t *testing.T) {
	c, transport := served(t, client.WithClientInfo("Agent", "2.1.0"))

	if _, err := c.Tools(context.Background()); err != nil {
		t.Fatal(err)
	}

	for _, request := range transport.Requests() {
		meta, _ := request.Params["_meta"].(map[string]any)
		if meta["io.modelcontextprotocol/protocolVersion"] != latest {
			t.Fatalf("%s lacks the protocol version: %v", request.Method, meta)
		}
		if _, ok := meta["io.modelcontextprotocol/clientCapabilities"].(map[string]any); !ok {
			t.Fatalf("%s lacks the client capabilities: %v", request.Method, meta)
		}
		info, _ := meta["io.modelcontextprotocol/clientInfo"].(map[string]any)
		if info["name"] != "Agent" || info["version"] != "2.1.0" {
			t.Fatalf("%s lacks the client info: %v", request.Method, meta)
		}
	}
	transport.AssertHeader("tools/list", "Mcp-Method", "tools/list").AssertHeader("tools/list", "MCP-Protocol-Version", latest)
}

func TestItFallsBackToInitializeWhenDiscoveryIsNotImplemented(t *testing.T) {
	fake := scripted(t, func(method string, params map[string]any) any {
		switch method {
		case "server/discover":
			return &mcp.RPCError{Code: mcp.CodeMethodNotFound, Message: "Method not found"}
		case "initialize":
			return legacyInitialize(params["protocolVersion"].(string))
		}
		return nil
	})
	c := fake.Client()

	version, err := c.ProtocolVersion(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if version != "2025-11-25" {
		t.Fatalf("expected 2025-11-25, got %s", version)
	}
	result := c.InitializeResult()
	if result == nil || result.ServerInfo.Name != "Legacy" || result.Instructions != "Legacy instructions." {
		t.Fatalf("unexpected initialize result %+v", result)
	}
	fake.AssertSent("notifications/initialized")

	initialize := fake.Sent("initialize")[0]
	if _, ok := initialize.Params["_meta"]; ok {
		t.Fatal("the legacy handshake must not carry stateless metadata")
	}
	if len(initialize.Headers) != 0 {
		t.Fatalf("the legacy handshake must not mirror headers, got %v", initialize.Headers)
	}
}

func TestItFallsBackOnServerDefinedAndNullIDErrors(t *testing.T) {
	for name, reply := range map[string]any{
		"server defined": &mcp.RPCError{Code: -32000, Message: "Bad Request: No valid session ID provided"},
		"null id":        []byte(`{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":"Invalid Request"}}`),
		"parse error":    &mcp.RPCError{Code: mcp.CodeParseError, Message: "Parse error"},
	} {
		t.Run(name, func(t *testing.T) {
			c := scripted(t, func(method string, params map[string]any) any {
				if method == "server/discover" {
					return reply
				}
				return legacyInitialize("2025-11-25")
			}).Client()

			if _, err := c.ProtocolVersion(context.Background()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestItDoesNotFallBackWhenTheProbeFailsForAnotherReason(t *testing.T) {
	transport := scripted(t, func(method string, _ map[string]any) any {
		if method == "server/discover" {
			return &mcp.RPCError{Code: mcp.CodeInvalidParams, Message: "Invalid params"}
		}
		return legacyInitialize("2025-11-25")
	})

	err := transport.Client().Connect(context.Background())
	var rpcErr *mcp.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != mcp.CodeInvalidParams {
		t.Fatalf("expected the invalid params error, got %v", err)
	}
	transport.AssertNotSent("initialize")
}

func TestItRetriesWithAMutualVersionFromAnUnsupportedVersionError(t *testing.T) {
	transport := scripted(t, func(method string, params map[string]any) any {
		if method == "server/discover" {
			return &mcp.RPCError{Code: mcp.CodeUnsupportedProtocolVersion, Message: "Unsupported protocol version",
				Data: map[string]any{"supported": []any{"2025-06-18", "2024-11-05"}}}
		}
		return legacyInitialize(params["protocolVersion"].(string))
	})
	c := transport.Client()

	version, err := c.ProtocolVersion(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if version != "2025-06-18" {
		t.Fatalf("expected 2025-06-18, got %s", version)
	}
}

func TestItPropagatesAModernErrorWithoutAMutualVersion(t *testing.T) {
	transport := scripted(t, func(method string, _ map[string]any) any {
		return &mcp.RPCError{Code: mcp.CodeUnsupportedProtocolVersion, Message: "Unsupported protocol version",
			Data: map[string]any{"supported": []any{"2099-01-01"}}}
	})

	err := transport.Client().Connect(context.Background())
	var rpcErr *mcp.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != mcp.CodeUnsupportedProtocolVersion {
		t.Fatalf("expected the unsupported version error, got %v", err)
	}
	transport.AssertNotSent("initialize")
}

func TestItInitializesWhenDiscoveryListsOnlyALegacyVersion(t *testing.T) {
	transport := scripted(t, func(method string, params map[string]any) any {
		if method == "server/discover" {
			return modernDiscover("2025-06-18")
		}
		return legacyInitialize(params["protocolVersion"].(string))
	})
	c := transport.Client()

	version, err := c.ProtocolVersion(context.Background())
	if err != nil || version != "2025-06-18" {
		t.Fatalf("expected 2025-06-18, got %s, %v", version, err)
	}
	transport.AssertSent("initialize")
}

func TestItRejectsAServerWithNoVersionInCommon(t *testing.T) {
	c := scripted(t, func(string, map[string]any) any { return modernDiscover("2099-01-01") }).Client()

	err := c.Connect(context.Background())
	var clientErr *client.ClientError
	if !errors.As(err, &clientErr) || !contains(err.Error(), "The server supports protocol versions [2099-01-01]") {
		t.Fatalf("expected a version error, got %v", err)
	}
	if c.Connected() {
		t.Fatal("the client must not stay connected")
	}
}

func TestItRejectsAMalformedDiscoverResponse(t *testing.T) {
	c := scripted(t, func(string, map[string]any) any { return map[string]any{"capabilities": "nope"} }).Client()

	if err := c.Connect(context.Background()); err == nil || !contains(err.Error(), "Invalid discover response") {
		t.Fatalf("expected an invalid discover response error, got %v", err)
	}
}

func TestItRejectsAnInitializeVersionItDoesNotSpeak(t *testing.T) {
	c := scripted(t, func(method string, _ map[string]any) any {
		if method == "server/discover" {
			return &mcp.RPCError{Code: mcp.CodeMethodNotFound, Message: "nope"}
		}
		return legacyInitialize("2024-11-05")
	}).Client()

	err := c.Connect(context.Background())
	if err == nil || !contains(err.Error(), "The server chose protocol version [2024-11-05]") {
		t.Fatalf("expected a version error, got %v", err)
	}
}

func TestItSurfacesTheHandshakeFailureWhenTheFallbackFails(t *testing.T) {
	c := scripted(t, func(method string, _ map[string]any) any {
		if method == "server/discover" {
			return &mcp.RPCError{Code: mcp.CodeMethodNotFound, Message: "nope"}
		}
		return &mcp.RPCError{Code: mcp.CodeInternalError, Message: "initialize broke"}
	}).Client()

	err := c.Connect(context.Background())
	var rpcErr *mcp.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Message != "initialize broke" {
		t.Fatalf("expected the initialize error, got %v", err)
	}
}

func TestAPinnedModernVersionSkipsTheProbe(t *testing.T) {
	c, transport := served(t, client.WithProtocolVersion(latest))

	if _, err := c.Tools(context.Background()); err != nil {
		t.Fatal(err)
	}
	transport.AssertSentTimes("server/discover", 1).AssertNotSent("initialize")
}

func TestAPinnedLegacyVersionInitializesWithoutProbing(t *testing.T) {
	c, transport := served(t, client.WithProtocolVersion("2025-06-18"))

	version, err := c.ProtocolVersion(context.Background())
	if err != nil || version != "2025-06-18" {
		t.Fatalf("expected 2025-06-18, got %s, %v", version, err)
	}
	transport.AssertNotSent("server/discover").AssertSent("initialize").AssertSent("notifications/initialized")
	if got := transport.Sent("initialize")[0].Params["protocolVersion"]; got != "2025-06-18" {
		t.Fatalf("expected the pinned version offered, got %v", got)
	}
}

func TestItRejectsAServerThatWillNotSettleOnThePinnedVersion(t *testing.T) {
	c := scripted(t, func(string, map[string]any) any { return legacyInitialize("2025-11-25") }).
		Client(client.WithProtocolVersion("2025-06-18"))

	err := c.Connect(context.Background())
	if err == nil || !contains(err.Error(), "settled on protocol version [2025-11-25] while [2025-06-18] was requested") {
		t.Fatalf("expected a version mismatch, got %v", err)
	}
}

func TestItRejectsAProtocolVersionItDoesNotSupport(t *testing.T) {
	c, transport := served(t, client.WithProtocolVersion("2024-11-05"))

	err := c.Ping(context.Background())
	var clientErr *client.ClientError
	if !errors.As(err, &clientErr) || !contains(err.Error(), "does not support protocol version [2024-11-05]") {
		t.Fatalf("expected an unsupported version error, got %v", err)
	}
	transport.AssertNothingSent()
}

func TestItNegotiatesOnDemand(t *testing.T) {
	c, transport := served(t)

	if c.Connected() || c.DiscoverResult() != nil {
		t.Fatal("expected no connection before the first request")
	}
	transport.AssertNothingSent()

	if err := c.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !c.Connected() {
		t.Fatal("expected a connection after the first request")
	}
	transport.AssertSentTimes("server/discover", 2).AssertNotSent("ping")
}

func TestItRemembersALegacyServerAcrossReconnects(t *testing.T) {
	transport := scripted(t, func(method string, params map[string]any) any {
		if method == "server/discover" {
			return &mcp.RPCError{Code: mcp.CodeMethodNotFound, Message: "nope"}
		}
		if method == "initialize" {
			return legacyInitialize(params["protocolVersion"].(string))
		}
		return nil
	})
	c := transport.Client()
	ctx := context.Background()

	if err := c.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	if err := c.Connect(ctx); err != nil {
		t.Fatal(err)
	}

	transport.AssertSentTimes("server/discover", 1).AssertSentTimes("initialize", 2)
}

func TestItReprobesWhenARememberedLegacyServerTurnsModern(t *testing.T) {
	modernNow := false
	transport := scripted(t, func(method string, params map[string]any) any {
		switch {
		case method == "server/discover" && modernNow:
			return modernDiscover(latest)
		case method == "server/discover":
			return &mcp.RPCError{Code: mcp.CodeMethodNotFound, Message: "nope"}
		case method == "initialize" && modernNow:
			return &mcp.RPCError{Code: mcp.CodeMethodNotFound, Message: "initialize is gone"}
		case method == "initialize":
			return legacyInitialize(params["protocolVersion"].(string))
		}
		return nil
	})
	c := transport.Client()
	ctx := context.Background()

	if err := c.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	modernNow = true

	version, err := c.ProtocolVersion(ctx)
	if err != nil || version != latest {
		t.Fatalf("expected %s, got %s, %v", latest, version, err)
	}
}

func TestItRethrowsAnAuthorizationFailureWhenReinitializing(t *testing.T) {
	denied := false
	transport := scripted(t, func(method string, params map[string]any) any {
		if method == "server/discover" {
			return &mcp.RPCError{Code: mcp.CodeMethodNotFound, Message: "nope"}
		}
		return legacyInitialize("2025-11-25")
	})
	c := client.New(&denyingTransport{Transport: transport, denied: &denied})
	ctx := context.Background()

	if err := c.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	denied = true

	err := c.Connect(ctx)
	var authErr *client.AuthorizationRequiredError
	if !errors.As(err, &authErr) {
		t.Fatalf("expected an authorization error, got %v", err)
	}
	if got := len(transport.Sent("server/discover")); got != 1 {
		t.Fatalf("expected no second probe, got %d", got)
	}
}

// denyingTransport answers every message with 401 once denied.
type denyingTransport struct {
	client.Transport
	denied *bool
}

func (d *denyingTransport) Send(ctx context.Context, message []byte, headers map[string]string) error {
	if *d.denied {
		return &client.AuthorizationRequiredError{Message: "denied"}
	}

	return d.Transport.Send(ctx, message, headers)
}

func TestItAnswersServerPingsAndRefusesOtherServerRequests(t *testing.T) {
	var sent [][]byte
	transport := scripted(t, func(method string, _ map[string]any) any {
		return modernDiscover(latest)
	})
	c := client.New(&interjectingTransport{Transport: transport, sent: &sent})

	if err := c.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}

	if len(sent) != 2 {
		t.Fatalf("expected two answers to the server, got %d", len(sent))
	}
	if !contains(string(sent[0]), `"id":"s-1"`) || !contains(string(sent[0]), `"result":{}`) {
		t.Fatalf("expected an empty ping result, got %s", sent[0])
	}
	if !contains(string(sent[1]), `"id":"s-2"`) || !contains(string(sent[1]), `-32601`) {
		t.Fatalf("expected method not found, got %s", sent[1])
	}
}

// interjectingTransport sends a notification and two server requests before
// each response, keeping what the client answers them with.
type interjectingTransport struct {
	client.Transport
	sent    *[][]byte
	pending [][]byte
}

func (i *interjectingTransport) Send(ctx context.Context, message []byte, headers map[string]string) error {
	if contains(string(message), `"id":"s-`) {
		*i.sent = append(*i.sent, message)
		return nil
	}
	if contains(string(message), `"method"`) && contains(string(message), `"id"`) {
		i.pending = append(i.pending,
			[]byte(`{"jsonrpc":"2.0","method":"notifications/progress","params":{"progress":1}}`),
			[]byte(`{"jsonrpc":"2.0","id":"s-1","method":"ping"}`),
			[]byte(`{"jsonrpc":"2.0","id":"s-2","method":"sampling/createMessage","params":{}}`),
			[]byte(`{"jsonrpc":"2.0","id":999,"result":{}}`),
		)
	}

	return i.Transport.Send(ctx, message, headers)
}

func (i *interjectingTransport) Receive(ctx context.Context) ([]byte, error) {
	if len(i.pending) > 0 {
		next := i.pending[0]
		i.pending = i.pending[1:]
		return next, nil
	}

	return i.Transport.Receive(ctx)
}

func TestItRejectsMalformedResponses(t *testing.T) {
	for name, reply := range map[string][]byte{
		"not JSON":            []byte(`{nope`),
		"no jsonrpc version":  []byte(`{"id":1,"result":{}}`),
		"result and error":    []byte(`{"jsonrpc":"2.0","id":1,"result":{},"error":{"code":1,"message":"x"}}`),
		"no result nor error": []byte(`{"jsonrpc":"2.0","id":1}`),
		"error not an object": []byte(`{"jsonrpc":"2.0","id":1,"error":"broken"}`),
	} {
		t.Run(name, func(t *testing.T) {
			c := scripted(t, func(string, map[string]any) any { return reply }).Client(client.WithProtocolVersion(latest))

			err := c.Connect(context.Background())
			var clientErr *client.ClientError
			if !errors.As(err, &clientErr) {
				t.Fatalf("expected a client error, got %v", err)
			}
			var rpcErr *mcp.RPCError
			if errors.As(err, &rpcErr) {
				t.Fatalf("expected no JSON-RPC error, got %v", err)
			}
		})
	}
}

func TestAJSONRPCErrorKeepsTheConnectionOpen(t *testing.T) {
	transport := scripted(t, func(method string, _ map[string]any) any {
		if method == "server/discover" {
			return modernDiscover(latest)
		}
		return &mcp.RPCError{Code: -32002, Message: "Resource not found", Data: map[string]any{"uri": "x"}}
	})
	c := transport.Client()

	_, err := c.ReadResource(context.Background(), "weather://missing")
	var rpcErr *mcp.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != -32002 || rpcErr.Data.(map[string]any)["uri"] != "x" {
		t.Fatalf("expected the JSON-RPC error, got %v", err)
	}
	if !c.Connected() {
		t.Fatal("expected the client to stay connected after a JSON-RPC error")
	}
}

func TestATransportFailureAfterTheHandshakeDisconnects(t *testing.T) {
	broken := false
	transport := scripted(t, func(method string, _ map[string]any) any {
		switch {
		case broken:
			return []byte(`not json`)
		case method == "server/discover":
			return modernDiscover(latest)
		}
		return map[string]any{"prompts": []any{}}
	})
	c := transport.Client()
	ctx := context.Background()

	if err := c.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	broken = true
	if _, err := c.Prompts(ctx); err == nil {
		t.Fatal("expected the listing to fail")
	}
	if c.Connected() {
		t.Fatal("expected the client to disconnect")
	}

	broken = false
	if _, err := c.Prompts(ctx); err != nil {
		t.Fatal(err)
	}
	if got := len(transport.Sent("server/discover")); got != 2 {
		t.Fatalf("expected the client to reconnect, got %d probes", got)
	}
}

func TestPingAsksALegacyServerAndDiscoversAModernOne(t *testing.T) {
	legacy := clienttestFake(t).Legacy()
	if err := legacy.Client().Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
	legacy.AssertSentTimes("ping", 1)

	modern := clienttestFake(t)
	if err := modern.Client().Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
	modern.AssertNotSent("ping").AssertSentTimes("server/discover", 2)
}

func TestErrorTypesMatchTheirParents(t *testing.T) {
	timeout := error(&client.TimeoutError{Message: "slow"})
	var transportErr *client.TransportError
	var clientErr *client.ClientError
	if !errors.As(timeout, &transportErr) || !errors.As(timeout, &clientErr) {
		t.Fatal("a timeout must match TransportError and ClientError")
	}

	auth := error(&client.AuthorizationRequiredError{Challenge: client.Challenge{ResourceMetadataURL: "https://x/meta", Scope: "read write"}})
	var oauthErr *client.OAuthError
	if !errors.As(auth, &oauthErr) || !errors.As(auth, &clientErr) {
		t.Fatal("an authorization error must match OAuthError and ClientError")
	}
	query := auth.(*client.AuthorizationRequiredError).Query()
	if query.Get("resource_metadata") != "https://x/meta" || query.Get("scope") != "read write" {
		t.Fatalf("unexpected query %v", query)
	}
	if errors.As(auth, &transportErr) {
		t.Fatal("an authorization error is not a transport error")
	}
}

func TestSupportedVersionsAreNewestFirst(t *testing.T) {
	if !slices.Equal(client.SupportedProtocolVersions, []string{latest, "2025-11-25", "2025-06-18"}) {
		t.Fatalf("unexpected versions %v", client.SupportedProtocolVersions)
	}
}
