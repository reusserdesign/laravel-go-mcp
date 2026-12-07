package interop

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"go.laravel.com/web"

	mcp "github.com/reusserdesign/laravel-go-mcp"
	"github.com/reusserdesign/laravel-go-mcp/interop/everything"
)

// serveEnv names the server a re-run of the test binary serves over stdio,
// for the tests that start a server as a subprocess.
const serveEnv = "INTEROP_SERVE_STDIO"

func TestMain(m *testing.M) {
	switch os.Getenv(serveEnv) {
	case "ours":
		serveOursOverStdio()
	case "sdk":
		serveSDKOverStdio()
	default:
		os.Exit(m.Run())
	}
}

func serveOursOverStdio() {
	app, err := everything.App(everything.Env("http://localhost", nil), 0, nil)
	if err != nil {
		log.Fatal(err)
	}
	defer app.Close()
	if err := mcp.ServeStdio(app.Context(context.Background()), everything.Server(0), os.Stdin, os.Stdout); err != nil {
		log.Fatal(err)
	}
}

func serveSDKOverStdio() {
	if err := sdkServer(0).Run(context.Background(), &sdk.StdioTransport{}); err != nil {
		log.Fatal(err)
	}
}

// subprocess is a command that re-runs the test binary serving server
// ("ours" or "sdk") over stdio.
func subprocess(server string) (string, []string, map[string]string) {
	return os.Args[0], []string{"-test.run=^$"}, map[string]string{serveEnv: server}
}

// oursOptions configure the laravel-go-mcp server under test.
type oursOptions struct {
	pageSize   int
	env        map[string]string
	middleware []web.Middleware
}

// serveOurs serves the everything server over Streamable HTTP and returns
// its endpoint's URL. APP_URL is the server's own URL, as the OAuth
// metadata needs.
func serveOurs(t *testing.T, o oursOptions) string {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + listener.Addr().String()
	app, err := everything.App(everything.Env(base, o.env), o.pageSize, o.middleware)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })

	server := httptest.NewUnstartedServer(app)
	_ = server.Listener.Close()
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)

	return base + everything.Path
}

// oursOverPipes serves the everything server over in-process pipes, as
// stdio, and returns the client's ends.
func oursOverPipes(t *testing.T) (io.ReadCloser, io.WriteCloser) {
	t.Helper()

	app, err := everything.App(everything.Env("http://localhost", nil), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })

	clientReads, serverWrites := io.Pipe()
	serverReads, clientWrites := io.Pipe()
	ctx, cancel := context.WithCancel(app.Context(context.Background()))
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = mcp.ServeStdio(ctx, everything.Server(0), serverReads, serverWrites)
		_ = serverWrites.Close()
	}()
	t.Cleanup(func() {
		cancel()
		_ = clientWrites.Close()
		_ = serverReads.Close()
		<-done
	})

	return clientReads, clientWrites
}

// counting counts the JSON-RPC requests that reach handler, by method.
type counting struct {
	handler http.Handler

	mu    sync.Mutex
	calls map[string]int
}

func (c *counting) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		var message struct {
			Method string `json:"method"`
		}
		_ = json.Unmarshal(body, &message)
		c.mu.Lock()
		if c.calls == nil {
			c.calls = map[string]int{}
		}
		c.calls[message.Method]++
		c.mu.Unlock()
	}
	c.handler.ServeHTTP(w, r)
}

func (c *counting) count(method string) int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.calls[method]
}

// authServer is an OAuth authorization server for the tests: it registers
// any client, approves every authorization at once, checks PKCE, and issues
// token for the resource.
type authServer struct {
	t     *testing.T
	URL   string
	token string

	mu         sync.Mutex
	challenges map[string]string // code to code challenge
	registered []map[string]any
	authorized []url.Values
	exchanged  []url.Values
}

func newAuthServer(t *testing.T, token string) *authServer {
	t.Helper()

	a := &authServer{t: t, token: token, challenges: map[string]string{}}
	server := httptest.NewServer(a)
	t.Cleanup(server.Close)
	a.URL = server.URL

	return a
}

func (a *authServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()

	reply := func(status int, value any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(value)
	}

	switch r.URL.Path {
	case "/.well-known/oauth-authorization-server", "/.well-known/openid-configuration":
		reply(http.StatusOK, map[string]any{
			"issuer":                                a.URL,
			"authorization_endpoint":                a.URL + "/authorize",
			"token_endpoint":                        a.URL + "/token",
			"registration_endpoint":                 a.URL + "/register",
			"response_types_supported":              []string{"code"},
			"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
			"code_challenge_methods_supported":      []string{"S256"},
			"token_endpoint_auth_methods_supported": []string{"none", "client_secret_post"},
		})
	case "/register":
		var registration map[string]any
		_ = json.NewDecoder(r.Body).Decode(&registration)
		a.registered = append(a.registered, registration)
		registration["client_id"] = fmt.Sprintf("client-%d", len(a.registered))
		registration["token_endpoint_auth_method"] = "none"
		reply(http.StatusCreated, registration)
	case "/authorize":
		query := r.URL.Query()
		a.authorized = append(a.authorized, query)
		if query.Get("response_type") != "code" || query.Get("code_challenge_method") != "S256" || query.Get("code_challenge") == "" {
			http.Error(w, "PKCE with S256 is required", http.StatusBadRequest)
			return
		}
		code := fmt.Sprintf("code-%d", len(a.authorized))
		a.challenges[code] = query.Get("code_challenge")
		back, err := url.Parse(query.Get("redirect_uri"))
		if err != nil {
			http.Error(w, "bad redirect_uri", http.StatusBadRequest)
			return
		}
		values := back.Query()
		values.Set("code", code)
		values.Set("state", query.Get("state"))
		back.RawQuery = values.Encode()
		http.Redirect(w, r, back.String(), http.StatusFound)
	case "/token":
		_ = r.ParseForm()
		a.exchanged = append(a.exchanged, r.PostForm)
		challenge, ok := a.challenges[r.PostForm.Get("code")]
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != challenge {
			reply(http.StatusBadRequest, map[string]any{"error": "invalid_grant"})
			return
		}
		delete(a.challenges, r.PostForm.Get("code"))
		reply(http.StatusOK, map[string]any{"access_token": a.token, "token_type": "Bearer", "expires_in": 3600})
	default:
		http.NotFound(w, r)
	}
}

// approve visits an authorization URL as a browser would, and returns the
// query the authorization server redirected back with.
func approve(ctx context.Context, authorizationURL string) (url.Values, error) {
	browser := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, authorizationURL, nil)
	if err != nil {
		return nil, err
	}
	res, err := browser.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusFound {
		body, _ := io.ReadAll(res.Body)
		return nil, fmt.Errorf("authorization answered %d: %s", res.StatusCode, body)
	}
	location, err := url.Parse(res.Header.Get("Location"))
	if err != nil {
		return nil, err
	}

	return location.Query(), nil
}

// sdkServer is an official SDK server with what the client tests call.
func sdkServer(pageSize int) *sdk.Server {
	server := sdk.NewServer(&sdk.Implementation{Name: "sdk-server", Version: "1.9.0"}, &sdk.ServerOptions{
		Instructions: "An official SDK server.",
		PageSize:     pageSize,
		CompletionHandler: func(_ context.Context, req *sdk.CompleteRequest) (*sdk.CompleteResult, error) {
			var values []string
			for _, candidate := range []string{"Paris", "Portland", "Tokyo"} {
				if strings.HasPrefix(strings.ToLower(candidate), strings.ToLower(req.Params.Argument.Value)) {
					values = append(values, candidate)
				}
			}
			return &sdk.CompleteResult{Completion: sdk.CompletionResultDetails{Values: values, Total: len(values)}}, nil
		},
	})

	type addInput struct {
		A int `json:"a"`
		B int `json:"b"`
	}
	type addOutput struct {
		Sum int `json:"sum"`
	}
	sdk.AddTool(server, &sdk.Tool{Name: "add_numbers", Description: "Adds two numbers."},
		func(_ context.Context, _ *sdk.CallToolRequest, in addInput) (*sdk.CallToolResult, addOutput, error) {
			if in.A > 1000 || in.B > 1000 {
				return nil, addOutput{}, errors.New("the numbers may not be greater than 1000")
			}
			return nil, addOutput{Sum: in.A + in.B}, nil
		})
	sdk.AddTool(server, &sdk.Tool{Name: "image", Description: "Returns an image."},
		func(context.Context, *sdk.CallToolRequest, any) (*sdk.CallToolResult, any, error) {
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.ImageContent{Data: everything.Image(), MIMEType: "image/png"}}}, nil, nil
		})
	sdk.AddTool(server, &sdk.Tool{Name: "failing", Description: "Always fails."},
		func(context.Context, *sdk.CallToolRequest, any) (*sdk.CallToolResult, any, error) {
			return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: "The record was not found."}}}, nil, nil
		})
	sdk.AddTool(server, &sdk.Tool{
		Name:        "weather",
		Description: "Gets the weather for a city, mirrored in Mcp-Param-City.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"city":{"type":"string","x-mcp-header":"City"}},"required":["city"]}`),
	}, func(_ context.Context, req *sdk.CallToolRequest, in struct {
		City string `json:"city"`
	}) (*sdk.CallToolResult, any, error) {
		header := ""
		if req.Extra != nil && req.Extra.Header != nil {
			header = req.Extra.Header.Get("Mcp-Param-City")
		}
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "The weather in " + in.City + " is sunny. header=" + header}}}, nil, nil
	})
	sdk.AddTool(server, &sdk.Tool{Name: "progress", Description: "Reports progress."},
		func(ctx context.Context, req *sdk.CallToolRequest, _ any) (*sdk.CallToolResult, any, error) {
			if token := req.Params.GetProgressToken(); token != nil {
				for _, done := range []float64{50, 100} {
					_ = req.Session.NotifyProgress(ctx, &sdk.ProgressNotificationParams{ProgressToken: token, Progress: done, Total: 100})
				}
			}
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "done"}}}, nil, nil
		})

	server.AddResource(&sdk.Resource{Name: "guide", URI: "test://guide", MIMEType: "text/markdown", Description: "A guide."},
		func(_ context.Context, req *sdk.ReadResourceRequest) (*sdk.ReadResourceResult, error) {
			return &sdk.ReadResourceResult{Contents: []*sdk.ResourceContents{{URI: req.Params.URI, MIMEType: "text/markdown", Text: "# Guide"}}}, nil
		})
	server.AddResource(&sdk.Resource{Name: "logo", URI: "test://logo", MIMEType: "image/png"},
		func(_ context.Context, req *sdk.ReadResourceRequest) (*sdk.ReadResourceResult, error) {
			return &sdk.ReadResourceResult{Contents: []*sdk.ResourceContents{{URI: req.Params.URI, MIMEType: "image/png", Blob: everything.Image()}}}, nil
		})
	server.AddResourceTemplate(&sdk.ResourceTemplate{Name: "city", URITemplate: "test://cities/{city}", MIMEType: "text/plain"},
		func(_ context.Context, req *sdk.ReadResourceRequest) (*sdk.ReadResourceResult, error) {
			city := strings.TrimPrefix(req.Params.URI, "test://cities/")
			return &sdk.ReadResourceResult{Contents: []*sdk.ResourceContents{{URI: req.Params.URI, MIMEType: "text/plain", Text: city + " is temperate."}}}, nil
		})

	server.AddPrompt(&sdk.Prompt{Name: "greet", Description: "Greets someone.", Arguments: []*sdk.PromptArgument{{Name: "name", Required: true}}},
		func(_ context.Context, req *sdk.GetPromptRequest) (*sdk.GetPromptResult, error) {
			return &sdk.GetPromptResult{Messages: []*sdk.PromptMessage{
				{Role: "assistant", Content: &sdk.TextContent{Text: "You greet people."}},
				{Role: "user", Content: &sdk.TextContent{Text: "Hello, " + req.Params.Arguments["name"] + "!"}},
			}}, nil
		})

	return server
}

// serveSDK serves server over Streamable HTTP, stateless or not, and returns
// the endpoint's URL and a count of the requests that reached it.
func serveSDK(t *testing.T, server *sdk.Server, stateless bool, wrap func(http.Handler) http.Handler) (string, *counting) {
	t.Helper()

	var handler http.Handler = sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, &sdk.StreamableHTTPOptions{Stateless: stateless})
	counted := &counting{handler: handler}
	handler = counted
	if wrap != nil {
		handler = wrap(handler)
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", handler)
	httpServer := httptest.NewServer(mux)
	t.Cleanup(httpServer.Close)

	return httpServer.URL + "/mcp", counted
}

func testContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)

	return ctx
}

// waitFor waits up to two seconds for done.
func waitFor(t *testing.T, done func() bool) {
	t.Helper()

	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if done() {
			return
		}
	}
}
