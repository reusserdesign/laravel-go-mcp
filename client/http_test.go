package client_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	mcp "github.com/reusserdesign/laravel-go-mcp"
	"github.com/reusserdesign/laravel-go-mcp/client"
	"github.com/reusserdesign/laravel-go-mcp/client/clienttest"
)

// webApp is a web client of the weather server the application serves at
// /mcp/weather, reached over Streamable HTTP in memory.
func webApp(t *testing.T, options ...client.Option) *client.Client {
	t.Helper()

	a := app(t, mcp.New(mcp.Web("/mcp/weather", weather())))
	options = append([]client.Option{client.WithHTTPClient(clienttest.HTTPClient(a.Client))}, options...)

	return client.Web("https://app.example.test/mcp/weather", options...)
}

func TestItTalksToARealServerOverStreamableHTTP(t *testing.T) {
	c := webApp(t)
	ctx := context.Background()

	version, err := c.ProtocolVersion(ctx)
	if err != nil || version != latest {
		t.Fatalf("expected %s, got %s, %v", latest, version, err)
	}
	tools, err := c.Tools(ctx)
	if err != nil || len(tools) != 4 {
		t.Fatalf("expected four tools, got %v, %v", names(tools), err)
	}
	result, err := c.CallTool(ctx, "current-weather", map[string]any{"location": "Lisbon"})
	if err != nil || result.Text() != "The weather in Lisbon is sunny." {
		t.Fatalf("unexpected result %v, %v", result, err)
	}
	read, err := c.ReadResource(ctx, "weather://guidelines")
	if err != nil || read.Content() != "# Guidelines" {
		t.Fatalf("unexpected resource %v, %v", read, err)
	}
	if err := c.Ping(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestTheRealServerAcceptsTheMirroredHeadersOfAListedTool(t *testing.T) {
	c := webApp(t)
	ctx := context.Background()

	tool, err := c.Tool(ctx, "regional-alerts")
	if err != nil {
		t.Fatal(err)
	}
	result, err := tool.Call(ctx, map[string]any{"region": "Zürich"})
	if err != nil || result.Text() != "No alerts in Zürich." {
		t.Fatalf("unexpected result %v, %v", result, err)
	}
}

func TestAnUnlistedToolCallRecoversFromTheRealServersHeaderMismatch(t *testing.T) {
	c := webApp(t)

	result, err := c.CallTool(context.Background(), "regional-alerts", map[string]any{"region": "us-east1"})
	if err != nil || result.Text() != "No alerts in us-east1." {
		t.Fatalf("expected the retried call to succeed, got %v, %v", result, err)
	}
}

func TestALegacyServerConnectsWithASession(t *testing.T) {
	legacy, server := newLegacyHTTPServer(t)
	c := client.Web(server.URL)
	ctx := context.Background()

	version, err := c.ProtocolVersion(ctx)
	if err != nil || version != "2025-11-25" {
		t.Fatalf("expected 2025-11-25, got %s, %v", version, err)
	}
	result, err := c.CallTool(ctx, "legacy-tool", nil)
	if err != nil || result.Text() != "legacy result" {
		t.Fatalf("unexpected result %v, %v", result, err)
	}

	if got := legacy.methods(); !slices.Equal(got, []string{"server/discover", "initialize", "notifications/initialized", "tools/call"}) {
		t.Fatalf("unexpected requests %v", got)
	}
	legacy.mu.Lock()
	initialize, initialized, call := legacy.requests[1], legacy.requests[2], legacy.requests[3]
	legacy.mu.Unlock()
	if initialize.Header.Get("Mcp-Protocol-Version") != "" || initialize.Header.Get("Mcp-Session-Id") != "" {
		t.Fatalf("initialize must carry neither a version nor a session: %v", initialize.Header)
	}
	if initialized.Header.Get("Mcp-Session-Id") != "session-1" || initialized.Header.Get("Mcp-Protocol-Version") != "2025-11-25" {
		t.Fatalf("expected the session and version after initialize: %v", initialized.Header)
	}
	if call.Header.Get("Mcp-Session-Id") != "session-1" || call.Header.Get("Mcp-Method") != "" {
		t.Fatalf("expected the session and no mirrored headers: %v", call.Header)
	}

	_ = c.Close()
	legacy.mu.Lock()
	deleted := slices.Clone(legacy.deleted)
	legacy.mu.Unlock()
	if !slices.Equal(deleted, []string{"session-1"}) {
		t.Fatalf("expected the session ended with a DELETE, got %v", deleted)
	}
}

func TestAnExpiredSessionReconnectsAndRetriesOnce(t *testing.T) {
	legacy, server := newLegacyHTTPServer(t)
	c := client.Web(server.URL)
	ctx := context.Background()

	if _, err := c.Tools(ctx); err != nil {
		t.Fatal(err)
	}
	legacy.expireAll()

	tools, err := c.Tools(ctx)
	if err != nil || len(tools) != 1 {
		t.Fatalf("expected the retried listing, got %v, %v", names(tools), err)
	}
	methods := legacy.methods()
	if initializes := countOf(methods, "initialize"); initializes != 2 {
		t.Fatalf("expected a second initialize, got %v", methods)
	}
	if probes := countOf(methods, "server/discover"); probes != 1 {
		t.Fatalf("expected the remembered legacy server not to be probed again, got %v", methods)
	}
}

func countOf(values []string, value string) int {
	count := 0
	for _, each := range values {
		if each == value {
			count++
		}
	}

	return count
}

func TestA404WithoutASessionIsAnError(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(server.Close)

	err := client.Web(server.URL).Connect(context.Background())
	var transportErr *client.TransportError
	if err == nil || !contains(err.Error(), "Unexpected HTTP status [404]") || errors.As(err, &transportErr) {
		t.Fatalf("expected an unexpected status error, got %v", err)
	}
}

func TestItParsesServerSentEvents(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.UnmarshalRead(r.Body, &body)
		w.Header().Set("Content-Type", "text/event-stream")
		id, _ := json.Marshal(body["id"])
		if body["method"] == "server/discover" {
			fmt.Fprintf(w, ": a comment\n\ndata:\n\nevent: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{\"progress\":1}}\n\n")
			encoded, _ := json.Marshal(modernDiscover(latest))
			fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":%s}\n\n", id, encoded)
			return
		}
		fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"id\":%s,\n", id)
		fmt.Fprintf(w, "data: \"result\":{\"tools\":[{\"name\":\"streamed\"}]}}\n\n")
	}))
	t.Cleanup(server.Close)

	tools, err := client.Web(server.URL).Tools(context.Background())
	if err != nil || len(tools) != 1 || tools[0].Name != "streamed" {
		t.Fatalf("expected the streamed tool, got %v, %v", names(tools), err)
	}
}

func TestALegacyServerMayAnswerWithEventStreams(t *testing.T) {
	legacy, server := newLegacyHTTPServer(t)
	legacy.sse = true

	result, err := client.Web(server.URL).CallTool(context.Background(), "legacy-tool", nil)
	if err != nil || result.Text() != "legacy result" {
		t.Fatalf("unexpected result %v, %v", result, err)
	}
}

func TestAServerRequestOverAnEventStreamFails(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"jsonrpc\":\"2.0\",\"id\":\"s1\",\"method\":\"sampling/createMessage\"}\n\n")
	}))
	t.Cleanup(server.Close)

	err := client.Web(server.URL, client.WithProtocolVersion(latest)).Connect(context.Background())
	if err == nil || !contains(err.Error(), "initiated a request over the SSE stream") {
		t.Fatalf("expected the server request refused, got %v", err)
	}
}

func TestA401CarriesTheParsedChallenge(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope", scope="mcp:read mcp:write", resource_metadata="https://mcp.example.com/.well-known/oauth-protected-resource/mcp", error_description="The \"write\" scope is needed"`)
			w.WriteHeader(status)
		}))
		t.Cleanup(server.Close)

		_, err := client.Web(server.URL).Tools(context.Background())
		var authErr *client.AuthorizationRequiredError
		if !errors.As(err, &authErr) {
			t.Fatalf("expected an authorization error for %d, got %v", status, err)
		}
		challenge := authErr.Challenge
		if challenge.Error != "insufficient_scope" || challenge.Scope != "mcp:read mcp:write" ||
			authErr.ResourceMetadataURL() != "https://mcp.example.com/.well-known/oauth-protected-resource/mcp" ||
			challenge.ErrorDescription != `The "write" scope is needed` {
			t.Fatalf("unexpected challenge %+v", challenge)
		}
	}
}

func TestParseChallengeToleratesEmptyAndUnquotedHeaders(t *testing.T) {
	if challenge := client.ParseChallenge(""); challenge != (client.Challenge{}) {
		t.Fatalf("expected an empty challenge, got %+v", challenge)
	}
	challenge := client.ParseChallenge(`Bearer realm=mcp, Resource_Metadata=https://x.example/meta`)
	if challenge.ResourceMetadataURL != "https://x.example/meta" {
		t.Fatalf("unexpected challenge %+v", challenge)
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	var followed bool
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed = true }))
	t.Cleanup(target.Close)
	server := httptest.NewServer(http.RedirectHandler(target.URL, http.StatusTemporaryRedirect))
	t.Cleanup(server.Close)

	err := client.Web(server.URL).Connect(context.Background())
	var transportErr *client.TransportError
	if !errors.As(err, &transportErr) || !contains(err.Error(), "responded with a redirect [307], which is not followed") {
		t.Fatalf("expected a redirect error, got %v", err)
	}
	if followed {
		t.Fatal("the redirect must not be followed")
	}
}

func TestAJSONRPCErrorInA400IsReadAsTheServersAnswer(t *testing.T) {
	var seen []string
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.UnmarshalRead(r.Body, &body)
		mu.Lock()
		seen = append(seen, fmt.Sprint(body["method"]))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch body["method"] {
		case "server/discover":
			w.WriteHeader(http.StatusBadRequest)
			encoded, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": body["id"], "error": map[string]any{
				"code": -32022, "message": "Unsupported protocol version", "data": map[string]any{"supported": []any{"2025-06-18"}},
			}})
			_, _ = w.Write(encoded)
		case "initialize":
			encoded, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": body["id"], "result": legacyInitialize("2025-06-18")})
			_, _ = w.Write(encoded)
		default:
			w.WriteHeader(http.StatusAccepted)
		}
	}))
	t.Cleanup(server.Close)

	version, err := client.Web(server.URL).ProtocolVersion(context.Background())
	if err != nil || version != "2025-06-18" {
		t.Fatalf("expected 2025-06-18, got %s, %v", version, err)
	}
}

func TestItFallsBackWhenAGatewayRejectsTheProbe(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.UnmarshalRead(r.Body, &body)
		if r.Header.Get("Mcp-Protocol-Version") == latest {
			http.Error(w, "unknown header", http.StatusBadRequest)
			return
		}
		if body["method"] == "initialize" {
			encoded, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": body["id"], "result": legacyInitialize("2025-11-25")})
			_, _ = w.Write(encoded)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(server.Close)

	version, err := client.Web(server.URL).ProtocolVersion(context.Background())
	if err != nil || version != "2025-11-25" {
		t.Fatalf("expected the fallback, got %s, %v", version, err)
	}
}

func TestItReportsTheRejectionAlongsideAFailedFallback(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusMethodNotAllowed)
	}))
	t.Cleanup(server.Close)

	err := client.Web(server.URL).Connect(context.Background())
	if err == nil || !contains(err.Error(), "rejected the request with HTTP status [405]. The legacy handshake also failed") {
		t.Fatalf("expected both failures, got %v", err)
	}
}

func TestItKeepsAnAuthorizationFailureFromTheFallbackIntact(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Mcp-Protocol-Version") == latest {
			http.Error(w, "nope", http.StatusBadRequest)
			return
		}
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="https://x.example/meta"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(server.Close)

	err := client.Web(server.URL).Connect(context.Background())
	var authErr *client.AuthorizationRequiredError
	if !errors.As(err, &authErr) || authErr.ResourceMetadataURL() != "https://x.example/meta" {
		t.Fatalf("expected the authorization error, got %v", err)
	}
}

func TestItDoesNotFallBackWhenTheEndpointIsUnavailable(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)

	err := client.Web(server.URL).Connect(context.Background())
	if err == nil || !contains(err.Error(), "Unexpected HTTP status [503]") {
		t.Fatalf("expected an unavailable error, got %v", err)
	}
	if requests != 1 {
		t.Fatalf("expected no fallback, got %d requests", requests)
	}
}

func TestAConnectionFailureIsAClientError(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	url := server.URL
	server.Close()

	err := client.Web(url).Connect(context.Background())
	var clientErr *client.ClientError
	if !errors.As(err, &clientErr) || !contains(err.Error(), "HTTP request to ["+url+"] failed") {
		t.Fatalf("expected a connection error, got %v", err)
	}
}

func TestASlowServerTimesOut(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() { close(release); server.Close() })

	err := client.Web(server.URL, client.WithTimeout(50*time.Millisecond), client.WithProtocolVersion(latest)).Connect(context.Background())
	var timeoutErr *client.TimeoutError
	if !errors.As(err, &timeoutErr) {
		t.Fatalf("expected a timeout, got %v", err)
	}
}

// recordingServer answers as a modern server, recording each request's
// headers.
func recordingServer(t *testing.T) (*httptest.Server, func() []http.Header) {
	var mu sync.Mutex
	var headers []http.Header
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.UnmarshalRead(r.Body, &body)
		mu.Lock()
		headers = append(headers, r.Header.Clone())
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("MCP-Session-Id", "ignored-by-modern-clients")
		result := any(map[string]any{"tools": []any{}})
		if body["method"] == "server/discover" {
			result = modernDiscover(latest)
		}
		encoded, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": body["id"], "result": result})
		_, _ = w.Write(encoded)
	}))
	t.Cleanup(server.Close)

	return server, func() []http.Header {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(headers)
	}
}

func TestItSendsTokensAndCustomHeadersButNeverOverridesMcpHeaders(t *testing.T) {
	server, headers := recordingServer(t)
	c := client.Web(server.URL,
		client.WithToken("secret"),
		client.WithHeaders(map[string]string{"X-Readonly": "true", "mcp-method": "evil", "MCP-Protocol-Version": "1999-01-01"}),
		client.WithHeaders(map[string]string{"X-Second": "yes"}),
	)

	if _, err := c.Tools(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, header := range headers() {
		if header.Get("Authorization") != "Bearer secret" || header.Get("X-Readonly") != "true" || header.Get("X-Second") != "yes" {
			t.Fatalf("missing headers: %v", header)
		}
		if header.Get("Mcp-Protocol-Version") != latest || header.Get("Mcp-Session-Id") != "" {
			t.Fatalf("unexpected protocol headers: %v", header)
		}
		if header.Get("Accept") != "application/json, text/event-stream" {
			t.Fatalf("unexpected Accept: %v", header.Get("Accept"))
		}
	}
	if last := headers()[len(headers())-1]; last.Get("Mcp-Method") != "tools/list" {
		t.Fatalf("custom headers must not override Mcp-Method: %v", last)
	}
}

func TestACustomAuthorizationHeaderReplacesTheToken(t *testing.T) {
	server, headers := recordingServer(t)
	c := client.Web(server.URL, client.WithToken("secret"), client.WithHeaders(map[string]string{"authorization": "Basic abc"}))

	if err := c.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := headers()[0].Values("Authorization"); !slices.Equal(got, []string{"Basic abc"}) {
		t.Fatalf("expected only the custom Authorization, got %v", got)
	}
}

func TestATokenSourceIsAskedForEachRequest(t *testing.T) {
	server, headers := recordingServer(t)
	calls := 0
	c := client.Web(server.URL, client.WithTokenSource(func(context.Context) (string, error) {
		calls++
		return fmt.Sprintf("token-%d", calls), nil
	}))

	if _, err := c.Tools(context.Background()); err != nil {
		t.Fatal(err)
	}
	all := headers()
	if all[0].Get("Authorization") != "Bearer token-1" || all[1].Get("Authorization") != "Bearer token-2" {
		t.Fatalf("expected fresh tokens, got %v and %v", all[0].Get("Authorization"), all[1].Get("Authorization"))
	}

	failing := client.Web(server.URL, client.WithTokenSource(func(context.Context) (string, error) {
		return "", &client.OAuthError{Message: "refresh failed"}
	}))
	err := failing.Connect(context.Background())
	var oauthErr *client.OAuthError
	if !errors.As(err, &oauthErr) {
		t.Fatalf("expected the token source's error, got %v", err)
	}
}

func TestNotificationsAcceptEmptyAnd202Answers(t *testing.T) {
	transport := client.NewHTTPTransport("")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/empty" {
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(server.Close)

	for _, path := range []string{"/empty", "/accepted"} {
		transport = client.NewHTTPTransport(server.URL + path)
		if err := transport.Send(context.Background(), []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`), nil); err != nil {
			t.Fatal(err)
		}
		if _, err := transport.Receive(context.Background()); err == nil || err.Error() != "No message available from the HTTP transport." {
			t.Fatalf("expected nothing queued, got %v", err)
		}
	}
}

func TestTheHTTPTransportKeepsTheSessionWithinAnEraOnly(t *testing.T) {
	var mu sync.Mutex
	var sessions []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sessions = append(sessions, r.Header.Get("Mcp-Session-Id"))
		mu.Unlock()
		w.Header().Set("MCP-Session-Id", "abc")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	}))
	t.Cleanup(server.Close)

	transport := client.NewHTTPTransport(server.URL)
	send := func(version string) {
		transport.UseProtocol(version)
		if err := transport.Send(context.Background(), []byte(`{}`), nil); err != nil {
			t.Fatal(err)
		}
		_, _ = transport.Receive(context.Background())
	}
	send("2025-11-25")
	send("2025-06-18")
	send(latest)
	send("2025-11-25")

	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(sessions, []string{"", "abc", "", ""}) {
		t.Fatalf("unexpected sessions %v", sessions)
	}
}
