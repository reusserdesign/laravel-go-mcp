package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

// DefaultTimeout is how long a transport waits for a response unless
// [WithTimeout] says otherwise.
const DefaultTimeout = 30 * time.Second

// HTTPTransport reaches a server over Streamable HTTP: each message is a
// POST, answered with JSON or a server-sent event stream. It sends the
// headers of the negotiated protocol version, keeps the MCP-Session-Id of a
// legacy server and ends that session with a DELETE on Close, and follows no
// redirects.
type HTTPTransport struct {
	url         string
	client      *http.Client
	token       string
	tokenSource TokenSource
	headers     map[string]string
	timeout     time.Duration

	mu          sync.Mutex
	version     string
	sessionID   string
	initialized bool
	queue       [][]byte
}

// TokenSource returns the bearer token for a request, such as one that
// refreshes an OAuth access token before it expires.
type TokenSource func(ctx context.Context) (string, error)

// NewHTTPTransport returns a transport for the MCP endpoint at url.
func NewHTTPTransport(url string) *HTTPTransport {
	t := &HTTPTransport{url: url, headers: map[string]string{}, timeout: DefaultTimeout}
	t.SetHTTPClient(nil)

	return t
}

// URL is the endpoint's URL.
func (t *HTTPTransport) URL() string { return t.url }

// Headers are the custom headers sent with every request.
func (t *HTTPTransport) Headers() map[string]string { return maps.Clone(t.headers) }

// SetToken sends token as a bearer token with every request.
func (t *HTTPTransport) SetToken(token string) {
	t.token, t.tokenSource = token, nil
}

// SetTokenSource sends the token source's token as a bearer token with every
// request.
func (t *HTTPTransport) SetTokenSource(source TokenSource) {
	t.token, t.tokenSource = "", source
}

// SetHeaders adds custom headers to every request, replacing default headers
// of the same name, such as Authorization. Headers starting with Mcp- belong
// to the protocol and are never overridden.
func (t *HTTPTransport) SetHeaders(headers map[string]string) {
	maps.Copy(t.headers, headers)
}

// SetTimeout sets how long a request may take, including reading its
// response. Zero leaves it to the request's context.
func (t *HTTPTransport) SetTimeout(timeout time.Duration) { t.timeout = timeout }

// SetHTTPClient sends requests through client, or http.DefaultClient when
// it's nil. Redirects are never followed whatever the client's policy.
func (t *HTTPTransport) SetHTTPClient(client *http.Client) {
	if client == nil {
		client = http.DefaultClient
	}
	clone := *client
	clone.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	t.client = &clone
}

// Connect forgets any earlier session.
func (t *HTTPTransport) Connect(context.Context) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.reset()

	return nil
}

// Close ends a legacy session with a DELETE, if there is one.
func (t *HTTPTransport) Close() error {
	t.mu.Lock()
	sessionID := t.sessionID
	headers := t.eraHeaders()
	t.reset()
	t.mu.Unlock()

	if sessionID == "" {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, t.url, nil)
	if err != nil {
		return nil
	}
	if err := t.addHeaders(ctx, req.Header, headers, nil); err != nil {
		return nil
	}
	if res, err := t.client.Do(req); err == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
		res.Body.Close()
	}

	return nil
}

// UseProtocol sends the headers of version from now on. Switching between a
// stateless version and a legacy one drops the legacy session.
func (t *HTTPTransport) UseProtocol(version string) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.version != "" && modern(t.version) != modern(version) {
		t.sessionID = ""
		t.initialized = false
	}
	t.version = version
}

// Send posts message and queues the messages the server answers with.
func (t *HTTPTransport) Send(ctx context.Context, message []byte, mirrored map[string]string) error {
	t.mu.Lock()
	hadSession := t.sessionID != ""
	era := t.eraHeaders()
	t.mu.Unlock()

	if t.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, t.timeout)
		defer cancel()
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.url, bytes.NewReader(message))
	if err != nil {
		return &ClientError{Message: fmt.Sprintf("HTTP request to [%s] failed: %v", t.url, err), Err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	if err := t.addHeaders(ctx, req.Header, era, mirrored); err != nil {
		return err
	}

	res, err := t.client.Do(req)
	if err != nil {
		t.mu.Lock()
		t.reset()
		t.mu.Unlock()

		return t.failure(err)
	}
	defer res.Body.Close()

	t.mu.Lock()
	defer t.mu.Unlock()

	if res.StatusCode >= 300 && res.StatusCode < 400 {
		t.reset()
		return &TransportError{Message: fmt.Sprintf("The endpoint [%s] responded with a redirect [%d], which is not followed.", t.url, res.StatusCode)}
	}

	t.captureSessionID(res)

	if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden {
		t.reset()
		return &AuthorizationRequiredError{
			Message:   fmt.Sprintf("The server responded with HTTP %d for endpoint [%s]. Authorization is required.", res.StatusCode, t.url),
			Challenge: ParseChallenge(res.Header.Get("WWW-Authenticate")),
		}
	}

	if res.StatusCode == http.StatusNotFound && hadSession {
		t.reset()
		return &sessionExpiredError{message: fmt.Sprintf("Session expired. The server responded with HTTP 404 for endpoint [%s].", t.url)}
	}

	if res.StatusCode < 200 || res.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(res.Body, maxErrorBody))
		content := bytes.TrimSpace(body)
		if isRPCError(content) {
			t.queue = append(t.queue, content)
			return nil
		}
		if res.StatusCode == http.StatusNotFound || (res.StatusCode >= 500 && res.StatusCode != http.StatusNotImplemented) {
			t.reset()
			return clientErrorf("Unexpected HTTP status [%d] from endpoint [%s].", res.StatusCode, t.url)
		}
		t.reset()

		return &TransportError{Message: fmt.Sprintf("The endpoint [%s] rejected the request with HTTP status [%d].", t.url, res.StatusCode)}
	}

	if t.version != "" && !modern(t.version) {
		t.initialized = true
	}

	if strings.Contains(res.Header.Get("Content-Type"), "text/event-stream") {
		return t.readEvents(res.Body)
	}

	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.reset()
		return t.failure(err)
	}
	content := bytes.TrimSpace(body)
	if res.StatusCode == http.StatusAccepted || len(content) == 0 {
		return nil
	}
	t.queue = append(t.queue, content)

	return nil
}

// Receive returns the next queued message.
func (t *HTTPTransport) Receive(context.Context) ([]byte, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if len(t.queue) == 0 {
		return nil, clientErrorf("No message available from the HTTP transport.")
	}
	message := t.queue[0]
	t.queue = t.queue[1:]

	return message, nil
}

// Identity is the endpoint and custom headers, with the bearer token as the
// credentials.
func (t *HTTPTransport) Identity(ctx context.Context) (Identity, error) {
	token, err := t.bearer(ctx)
	if err != nil {
		return Identity{}, err
	}

	return Identity{
		Server:      map[string]any{"driver": "http", "url": t.url, "headers": t.headers},
		Credentials: map[string]any{"token": token},
	}, nil
}

const maxErrorBody = 1 << 20

// failure is the error of a request that failed before a response arrived.
func (t *HTTPTransport) failure(err error) error {
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return &TimeoutError{Message: fmt.Sprintf("HTTP request to [%s] timed out.", t.url), Err: err}
	}

	return &ClientError{Message: fmt.Sprintf("HTTP request to [%s] failed: %v", t.url, err), Err: err}
}

func (t *HTTPTransport) bearer(ctx context.Context) (string, error) {
	if t.tokenSource == nil {
		return t.token, nil
	}
	token, err := t.tokenSource(ctx)
	if err != nil {
		return "", &ClientError{Message: "Unable to get an access token for the MCP server: " + err.Error(), Err: err}
	}

	return token, nil
}

// addHeaders sets the headers of a request: the defaults, the protocol's,
// the bearer token, then custom headers, which may replace the defaults and
// the token but never an Mcp- header.
func (t *HTTPTransport) addHeaders(ctx context.Context, header http.Header, era, mirrored map[string]string) error {
	header.Set("Accept", "application/json, text/event-stream")
	for name, value := range era {
		header.Set(name, value)
	}
	for name, value := range mirrored {
		header.Set(name, value)
	}

	token, err := t.bearer(ctx)
	if err != nil {
		return err
	}
	if token != "" {
		header.Set("Authorization", "Bearer "+token)
	}

	for name, value := range t.headers {
		if strings.HasPrefix(strings.ToLower(name), "mcp-") {
			continue
		}
		header.Set(name, value)
	}

	return nil
}

// eraHeaders are the headers of the protocol version: the version itself
// for a stateless one, and the session and, once initialized, the version
// for a legacy one.
func (t *HTTPTransport) eraHeaders() map[string]string {
	if t.version != "" && modern(t.version) {
		return map[string]string{"MCP-Protocol-Version": t.version}
	}

	headers := map[string]string{}
	if t.sessionID != "" {
		headers["MCP-Session-Id"] = t.sessionID
	}
	if t.initialized && t.version != "" {
		headers["MCP-Protocol-Version"] = t.version
	}

	return headers
}

func (t *HTTPTransport) captureSessionID(res *http.Response) {
	if t.version == "" || modern(t.version) {
		return
	}
	if id := res.Header.Get("MCP-Session-Id"); id != "" {
		t.sessionID = id
	}
}

// readEvents queues the data of each server-sent event.
func (t *HTTPTransport) readEvents(body io.Reader) error {
	reader := bufio.NewReader(body)
	var data []string

	flush := func() error {
		if len(data) == 0 {
			return nil
		}
		event := strings.TrimSpace(strings.Join(data, "\n"))
		data = nil
		if event == "" {
			return nil
		}

		var frame map[string]any
		if json.Unmarshal([]byte(event), &frame) == nil {
			_, hasMethod := frame["method"]
			_, hasID := frame["id"]
			if hasMethod && hasID && frame["id"] != nil {
				t.reset()
				return clientErrorf("The server initiated a request over the SSE stream, which this HTTP client does not support.")
			}
		}
		t.queue = append(t.queue, []byte(event))

		return nil
	}

	for {
		line, err := reader.ReadString('\n')
		trimmed := strings.TrimRight(line, "\r\n")
		switch {
		case trimmed == "" && err == nil:
			if ferr := flush(); ferr != nil {
				return ferr
			}
		case strings.HasPrefix(trimmed, "data:"):
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(trimmed, "data:"), " "))
		}

		if err != nil {
			if ferr := flush(); ferr != nil {
				return ferr
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
			t.reset()

			return &ClientError{Message: fmt.Sprintf("Reading the event stream from [%s] failed: %v", t.url, err), Err: err}
		}
	}
}

func (t *HTTPTransport) reset() {
	t.version = ""
	t.sessionID = ""
	t.initialized = false
	t.queue = nil
}

func isRPCError(content []byte) bool {
	var body map[string]any
	if json.Unmarshal(content, &body) != nil {
		return false
	}
	_, isObject := body["error"].(map[string]any)

	return body["jsonrpc"] == "2.0" && isObject
}

// Challenge is what a WWW-Authenticate header of a 401 or 403 says.
type Challenge struct {
	// ResourceMetadataURL is where the protected resource metadata is.
	ResourceMetadataURL string
	// Error is an OAuth error code, such as insufficient_scope.
	Error string
	// ErrorDescription describes the error.
	ErrorDescription string
	// Scope is the scope the request needs.
	Scope string
}

var challengeParameter = regexp.MustCompile(`([\w-]+)\s*=\s*("(?:[^"\\]|\\.)*"|[^,\s]+)`)

var quotedPair = regexp.MustCompile(`\\(.)`)

// ParseChallenge reads a WWW-Authenticate header, such as
// Bearer resource_metadata="https://example.com/.well-known/oauth-protected-resource".
func ParseChallenge(header string) Challenge {
	params := map[string]string{}
	for _, match := range challengeParameter.FindAllStringSubmatch(header, -1) {
		value := match[2]
		if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
			value = quotedPair.ReplaceAllString(value[1:len(value)-1], "$1")
		}
		params[strings.ToLower(match[1])] = value
	}

	return Challenge{
		ResourceMetadataURL: params["resource_metadata"],
		Error:               params["error"],
		ErrorDescription:    params["error_description"],
		Scope:               params["scope"],
	}
}
