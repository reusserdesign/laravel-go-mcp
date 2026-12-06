package client_test

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reusserdesign/laravel-go-mcp/client"
)

// oauthWorld is a protected MCP server at https://mcp.example.com/mcp and
// its authorization server at https://auth.example.com, both answered by
// one TLS test server that every host name reaches.
type oauthWorld struct {
	t      *testing.T
	server *httptest.Server

	mu            sync.Mutex
	resourceURL   string
	issuer        string
	prm           map[string]any
	rootPRM       map[string]any
	metadata      map[string]any
	metadataPath  string
	challenge     string
	addresses     map[string][]string
	clientID      string
	clientSecret  string
	issInCallback bool
	rotate        bool
	registration  map[string]any
	registrations []map[string]any
	grants        map[string]grant
	tokens        map[string]bool
	refreshes     map[string]string
	tokenRequests []tokenRequest
	probes        int
	next          int
}

type grant struct {
	challenge, redirectURI, clientID, resource, scope string
}

type tokenRequest struct {
	form   url.Values
	method string
	id     string
}

func newOAuthWorld(t *testing.T) *oauthWorld {
	w := &oauthWorld{
		t:            t,
		resourceURL:  "https://mcp.example.com/mcp",
		issuer:       "https://auth.example.com",
		metadataPath: "/.well-known/oauth-authorization-server",
		challenge:    `Bearer resource_metadata="https://mcp.example.com/.well-known/oauth-protected-resource/mcp"`,
		addresses: map[string][]string{
			"mcp.example.com":  {"93.184.216.34"},
			"auth.example.com": {"93.184.216.35"},
			"app.example.com":  {"93.184.216.36"},
		},
		clientID:     "configured-client",
		clientSecret: "configured-secret",
		grants:       map[string]grant{},
		tokens:       map[string]bool{},
		refreshes:    map[string]string{},
	}
	w.prm = map[string]any{
		"resource":              w.resourceURL,
		"authorization_servers": []any{w.issuer},
		"scopes_supported":      []any{"mcp:read", "mcp:write"},
	}
	w.metadata = map[string]any{
		"issuer":                                w.issuer,
		"authorization_endpoint":                w.issuer + "/authorize",
		"token_endpoint":                        w.issuer + "/token",
		"registration_endpoint":                 w.issuer + "/register",
		"code_challenge_methods_supported":      []any{"S256"},
		"token_endpoint_auth_methods_supported": []any{"client_secret_post", "client_secret_basic", "none"},
		"scopes_supported":                      []any{"mcp:read", "mcp:write", "offline_access"},
	}
	w.server = httptest.NewTLSServer(http.HandlerFunc(w.serve))
	t.Cleanup(w.server.Close)

	return w
}

func (w *oauthWorld) set(change func(w *oauthWorld)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	change(w)
}

// httpClient reaches the test server whatever host a URL names.
func (w *oauthWorld) httpClient() *http.Client {
	address := w.server.Listener.Addr().String()
	transport := &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, address)
		},
	}

	return &http.Client{Transport: transport}
}

func (w *oauthWorld) resolver() client.Resolver {
	return func(_ context.Context, host string) ([]string, error) {
		w.mu.Lock()
		defer w.mu.Unlock()
		if addresses, ok := w.addresses[host]; ok {
			return addresses, nil
		}
		return nil, fmt.Errorf("no such host %s", host)
	}
}

func (w *oauthWorld) options(more ...client.OAuthOption) []client.OAuthOption {
	return append([]client.OAuthOption{client.WithOAuthHTTPClient(w.httpClient()), client.WithResolver(w.resolver())}, more...)
}

func (w *oauthWorld) oauth(config client.OAuthConfig, more ...client.OAuthOption) *client.OAuthClient {
	return client.NewOAuthClient(w.resourceURL, config, w.options(more...)...)
}

func (w *oauthWorld) configured() client.OAuthConfig {
	return client.OAuthConfig{ClientID: w.clientID, ClientSecret: w.clientSecret, RedirectURI: "https://app.example.com/callback"}
}

// approve is the user approving at the authorization URL: it returns the
// query the authorization server sends them back with.
func (w *oauthWorld) approve(authorizationURL string) url.Values {
	w.t.Helper()

	parsed, err := url.Parse(authorizationURL)
	if err != nil {
		w.t.Fatal(err)
	}
	query := parsed.Query()
	if query.Get("code_challenge_method") != "S256" || query.Get("response_type") != "code" {
		w.t.Fatalf("unexpected authorization request %v", query)
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	w.next++
	code := fmt.Sprintf("code-%d", w.next)
	w.grants[code] = grant{
		challenge:   query.Get("code_challenge"),
		redirectURI: query.Get("redirect_uri"),
		clientID:    query.Get("client_id"),
		resource:    query.Get("resource"),
		scope:       query.Get("scope"),
	}
	callback := url.Values{"code": {code}, "state": {query.Get("state")}}
	if w.issInCallback {
		callback.Set("iss", w.issuer)
	}

	return callback
}

func (w *oauthWorld) requests() []tokenRequest {
	w.mu.Lock()
	defer w.mu.Unlock()

	return append([]tokenRequest(nil), w.tokenRequests...)
}

func (w *oauthWorld) serve(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()

	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	respond := func(status int, value any) {
		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(status)
		encoded, _ := json.Marshal(value)
		_, _ = rw.Write(encoded)
	}

	switch {
	case host == "mcp.example.com" && r.URL.Path == "/.well-known/oauth-protected-resource/mcp":
		if w.prm == nil {
			http.NotFound(rw, r)
			return
		}
		respond(http.StatusOK, w.prm)
	case host == "mcp.example.com" && r.URL.Path == "/.well-known/oauth-protected-resource":
		if w.rootPRM == nil {
			http.NotFound(rw, r)
			return
		}
		respond(http.StatusOK, w.rootPRM)
	case host == "mcp.example.com" && r.URL.Path == "/mcp":
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !w.tokens[token] {
			w.probes++
			rw.Header().Set("WWW-Authenticate", w.challenge)
			rw.WriteHeader(http.StatusUnauthorized)
			return
		}
		var body map[string]any
		_ = json.UnmarshalRead(r.Body, &body)
		result := any(map[string]any{"tools": []any{map[string]any{"name": "protected"}}})
		if body["method"] == "server/discover" {
			result = modernDiscover(latest)
		}
		respond(http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": body["id"], "result": result})
	case r.URL.Path == w.metadataPath && w.metadata != nil:
		respond(http.StatusOK, w.metadata)
	case r.URL.Path == "/register":
		var body map[string]any
		_ = json.UnmarshalRead(r.Body, &body)
		w.registrations = append(w.registrations, body)
		registration := w.registration
		if registration == nil {
			registration = map[string]any{"client_id": "registered-client"}
		}
		respond(http.StatusCreated, registration)
	case r.URL.Path == "/token":
		w.token(rw, r, respond)
	default:
		http.NotFound(rw, r)
	}
}

func (w *oauthWorld) token(_ http.ResponseWriter, r *http.Request, respond func(int, any)) {
	raw, _ := io.ReadAll(r.Body)
	form, _ := url.ParseQuery(string(raw))
	request := tokenRequest{form: form, method: "none", id: form.Get("client_id")}
	secret := form.Get("client_secret")
	if id, password, ok := r.BasicAuth(); ok {
		request.method, request.id, secret = "client_secret_basic", id, password
	} else if secret != "" {
		request.method = "client_secret_post"
	}
	w.tokenRequests = append(w.tokenRequests, request)

	invalid := func(reason string) {
		respond(http.StatusBadRequest, map[string]any{"error": "invalid_grant", "error_description": reason})
	}
	issue := func(scope string) {
		w.next++
		access, refresh := fmt.Sprintf("access-%d", w.next), fmt.Sprintf("refresh-%d", w.next)
		w.tokens[access] = true
		w.refreshes[refresh] = request.id
		respond(http.StatusOK, map[string]any{"access_token": access, "refresh_token": refresh, "expires_in": 3600, "token_type": "Bearer", "scope": scope})
	}

	switch form.Get("grant_type") {
	case "authorization_code":
		g, ok := w.grants[form.Get("code")]
		delete(w.grants, form.Get("code"))
		sum := sha256.Sum256([]byte(form.Get("code_verifier")))
		switch {
		case !ok:
			invalid("unknown code")
		case base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge:
			invalid("PKCE verification failed")
		case g.redirectURI != form.Get("redirect_uri") || g.clientID != request.id || g.resource != form.Get("resource"):
			invalid("the grant does not match")
		case request.id == w.clientID && secret != w.clientSecret:
			invalid("bad client secret")
		default:
			issue(g.scope)
		}
	case "refresh_token":
		owner, ok := w.refreshes[form.Get("refresh_token")]
		if !ok || owner != request.id {
			invalid("unknown refresh token")
			return
		}
		if !w.rotate {
			w.next++
			access := fmt.Sprintf("access-%d", w.next)
			w.tokens[access] = true
			respond(http.StatusOK, map[string]any{"access_token": access, "expires_in": "3600"})
			return
		}
		issue("")
	case "client_credentials":
		if request.id != w.clientID || secret != w.clientSecret {
			invalid("bad client")
			return
		}
		issue(form.Get("scope"))
	default:
		invalid("unsupported grant")
	}
}

func TestTheAuthorizationCodeFlowEndToEnd(t *testing.T) {
	w := newOAuthWorld(t)
	oauth := w.oauth(w.configured())
	ctx := context.Background()

	authorization, err := oauth.Authorize(ctx, "/dashboard")
	if err != nil {
		t.Fatal(err)
	}
	parsed, _ := url.Parse(authorization.URL)
	query := parsed.Query()
	if parsed.Host != "auth.example.com" || parsed.Path != "/authorize" || query.Get("client_id") != w.clientID ||
		query.Get("redirect_uri") != "https://app.example.com/callback" || query.Get("resource") != w.resourceURL ||
		query.Get("scope") != "mcp:read mcp:write offline_access" || query.Get("state") != authorization.Pending.State ||
		len(authorization.Pending.State) != 40 {
		t.Fatalf("unexpected authorization URL %s", authorization.URL)
	}
	if authorization.Pending.ReturnTo != "/dashboard" || authorization.Pending.TokenAuthMethod != client.AuthMethodClientSecretPost ||
		authorization.Pending.Issuer != w.issuer || authorization.Pending.TokenEndpoint != w.issuer+"/token" {
		t.Fatalf("unexpected pending authorization %+v", authorization.Pending)
	}

	token, err := oauth.Exchange(ctx, authorization.Pending, w.approve(authorization.URL))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(token.AccessToken, "access-") || token.RefreshToken == "" || token.ClientID != w.clientID ||
		token.ClientSecret != w.clientSecret || token.TokenEndpointAuthMethod != client.AuthMethodClientSecretPost ||
		token.Expired(time.Minute) || token.Scope != "mcp:read mcp:write offline_access" {
		t.Fatalf("unexpected token %+v", token)
	}
	if request := w.requests()[0]; request.method != "client_secret_post" || request.form.Get("code_verifier") != authorization.Pending.Verifier {
		t.Fatalf("unexpected token request %+v", request)
	}

	c := client.Web(w.resourceURL, client.WithHTTPClient(w.httpClient()), client.WithToken(token.AccessToken))
	tools, err := c.Tools(ctx)
	if err != nil || len(tools) != 1 || tools[0].Name != "protected" {
		t.Fatalf("expected the protected tools with the token, got %v, %v", names(tools), err)
	}
}

func TestAnAuthorizationRequiredErrorLeadsIntoTheFlow(t *testing.T) {
	w := newOAuthWorld(t)
	c := client.Web(w.resourceURL,
		client.WithHTTPClient(w.httpClient()),
		client.WithOAuth(w.configured()),
		client.WithOAuthOptions(client.WithResolver(w.resolver())),
	)
	ctx := context.Background()

	_, err := c.Tools(ctx)
	var required *client.AuthorizationRequiredError
	if !errors.As(err, &required) {
		t.Fatalf("expected authorization required, got %v", err)
	}

	oauth, err := c.OAuth(client.WithResourceMetadataURL(required.ResourceMetadataURL()), client.WithChallengeScope("mcp:write"))
	if err != nil {
		t.Fatal(err)
	}
	authorization, err := oauth.Authorize(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if scope := authorization.Pending.Scope; scope != "mcp:write offline_access" {
		t.Fatalf("expected the challenge's scope, got %q", scope)
	}
}

func TestOAuthNeedsAWebClientWithAConfiguration(t *testing.T) {
	if _, err := client.Web("https://mcp.example.com").OAuth(); err == nil || !contains(err.Error(), "No OAuth configuration found") {
		t.Fatalf("expected a configuration error, got %v", err)
	}
	var oauthErr *client.OAuthError
	if _, err := client.Local("true", nil).OAuth(); !errors.As(err, &oauthErr) || !contains(err.Error(), "does not support OAuth") {
		t.Fatalf("expected a web-only error, got %v", err)
	}
}

func TestItRegistersDynamicallyWithoutAClientID(t *testing.T) {
	w := newOAuthWorld(t)
	w.registration = map[string]any{"client_id": "registered-client", "client_secret": "registered-secret", "token_endpoint_auth_method": "client_secret_basic"}
	oauth := w.oauth(client.OAuthConfig{RedirectURI: "http://127.0.0.1:8123/callback"})
	ctx := context.Background()

	authorization, err := oauth.Authorize(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(w.registrations) != 1 {
		t.Fatalf("expected one registration, got %d", len(w.registrations))
	}
	body := w.registrations[0]
	if body["application_type"] != "native" || body["client_name"] != "Laravel MCP Client" ||
		body["token_endpoint_auth_method"] != "client_secret_post" || body["scope"] != "mcp:read mcp:write offline_access" {
		t.Fatalf("unexpected registration %v", body)
	}
	if authorization.Pending.ClientID != "registered-client" || authorization.Pending.TokenAuthMethod != "client_secret_basic" {
		t.Fatalf("unexpected pending authorization %+v", authorization.Pending)
	}

	token, err := oauth.Exchange(ctx, authorization.Pending, w.approve(authorization.URL))
	if err != nil {
		t.Fatal(err)
	}
	if request := w.requests()[0]; request.method != "client_secret_basic" || request.id != "registered-client" {
		t.Fatalf("expected basic authentication, got %+v", request)
	}
	if token.ClientSecret != "registered-secret" {
		t.Fatalf("expected the registered credentials kept, got %+v", token)
	}
}

func TestAWebRedirectURIRegistersAsAWebApplication(t *testing.T) {
	w := newOAuthWorld(t)
	if _, err := w.oauth(client.OAuthConfig{RedirectURI: "https://app.example.com/callback"}).Authorize(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if w.registrations[0]["application_type"] != "web" {
		t.Fatalf("expected a web application, got %v", w.registrations[0])
	}
}

func TestAPublicClientAuthenticatesWithNone(t *testing.T) {
	w := newOAuthWorld(t)
	oauth := w.oauth(client.OAuthConfig{ClientID: "public-client", RedirectURI: "https://app.example.com/callback"})
	ctx := context.Background()

	authorization, err := oauth.Authorize(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if authorization.Pending.TokenAuthMethod != client.AuthMethodNone {
		t.Fatalf("expected none, got %s", authorization.Pending.TokenAuthMethod)
	}
	if _, err := oauth.Exchange(ctx, authorization.Pending, w.approve(authorization.URL)); err != nil {
		t.Fatal(err)
	}
	if request := w.requests()[0]; request.method != "none" || request.id != "public-client" || request.form.Has("client_secret") {
		t.Fatalf("unexpected token request %+v", request)
	}
}

func TestBasicAuthenticationWhenTheServerSupportsOnlyIt(t *testing.T) {
	w := newOAuthWorld(t)
	w.metadata["token_endpoint_auth_methods_supported"] = []any{"client_secret_basic"}
	oauth := w.oauth(w.configured())

	token, err := oauth.ClientCredentials(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if request := w.requests()[0]; request.method != "client_secret_basic" || request.form.Has("client_secret") {
		t.Fatalf("expected basic authentication, got %+v", request)
	}
	if token.AccessToken == "" {
		t.Fatal("expected a token")
	}
}

func TestClientCredentials(t *testing.T) {
	w := newOAuthWorld(t)
	token, err := w.oauth(w.configured()).ClientCredentials(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	request := w.requests()[0]
	if request.form.Get("grant_type") != "client_credentials" || request.form.Get("scope") != "mcp:read mcp:write" ||
		request.form.Get("resource") != w.resourceURL || token.AccessToken == "" {
		t.Fatalf("unexpected request %+v or token %+v", request, token)
	}

	if _, err := w.oauth(client.OAuthConfig{}).ClientCredentials(context.Background()); err == nil || !contains(err.Error(), "client_id is required") {
		t.Fatalf("expected a client id error, got %v", err)
	}
}

func TestTheCallbackIsChecked(t *testing.T) {
	w := newOAuthWorld(t)
	w.metadata["authorization_response_iss_parameter_supported"] = true
	oauth := w.oauth(w.configured())
	ctx := context.Background()

	authorization, err := oauth.Authorize(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	pending := authorization.Pending

	for name, test := range map[string]struct {
		query url.Values
		want  string
	}{
		"server error":     {url.Values{"error": {"access_denied"}, "error_description": {"The user said no."}}, "returned an error [access_denied]: The user said no."},
		"bare error":       {url.Values{"error": {"access_denied"}}, "returned an error [access_denied]."},
		"no code":          {url.Values{"state": {pending.State}}, "did not include an authorization code"},
		"state mismatch":   {url.Values{"code": {"x"}, "state": {"forged"}, "iss": {w.issuer}}, "state parameter did not match"},
		"issuer mismatch":  {url.Values{"code": {"x"}, "state": {pending.State}, "iss": {"https://evil.example.com"}}, "Possible mix-up attack"},
		"missing issuer":   {url.Values{"code": {"x"}, "state": {pending.State}}, "missing the required iss parameter"},
		"empty state sent": {url.Values{"code": {"x"}, "iss": {w.issuer}}, "state parameter did not match"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := oauth.Exchange(ctx, pending, test.query)
			var oauthErr *client.OAuthError
			if !errors.As(err, &oauthErr) || !contains(err.Error(), test.want) {
				t.Fatalf("expected %q, got %v", test.want, err)
			}
		})
	}
	if len(w.requests()) != 0 {
		t.Fatal("no token request may be sent for a rejected callback")
	}

	w.issInCallback = true
	if _, err := oauth.Exchange(ctx, pending, w.approve(authorization.URL)); err != nil {
		t.Fatalf("expected the checked callback to pass, got %v", err)
	}
}

func TestATokenEndpointRefusalIsAnOAuthError(t *testing.T) {
	w := newOAuthWorld(t)
	oauth := w.oauth(w.configured())
	ctx := context.Background()

	authorization, _ := oauth.Authorize(ctx, "")
	query := w.approve(authorization.URL)
	tampered := authorization.Pending
	tampered.Verifier = "not-the-verifier"

	_, err := oauth.Exchange(ctx, tampered, query)
	if err == nil || !contains(err.Error(), "Token request to [https://auth.example.com/token] failed with status [400]") {
		t.Fatalf("expected the PKCE failure, got %v", err)
	}
}

func TestRefreshKeepsTheRefreshTokenAndCredentials(t *testing.T) {
	w := newOAuthWorld(t)
	oauth := w.oauth(w.configured())
	ctx := context.Background()

	original, err := oauth.ClientCredentials(ctx)
	if err != nil {
		t.Fatal(err)
	}
	original.ClientID, original.ClientSecret = w.clientID, w.clientSecret

	refreshed, err := oauth.Refresh(ctx, *original)
	if err != nil {
		t.Fatal(err)
	}
	if refreshed.AccessToken == original.AccessToken || refreshed.RefreshToken != original.RefreshToken ||
		refreshed.ClientID != w.clientID || refreshed.TokenEndpointAuthMethod != client.AuthMethodClientSecretPost ||
		refreshed.ExpiresAt.IsZero() {
		t.Fatalf("unexpected refreshed token %+v", refreshed)
	}
	request := w.requests()[1]
	if request.form.Get("grant_type") != "refresh_token" || request.form.Get("refresh_token") != original.RefreshToken ||
		request.form.Get("resource") != w.resourceURL {
		t.Fatalf("unexpected refresh request %+v", request)
	}

	if _, err := oauth.Refresh(ctx, client.TokenSet{AccessToken: "x"}); err == nil {
		t.Fatal("expected an error without a refresh token")
	}
}

func TestATokenSourceRefreshesAnExpiringToken(t *testing.T) {
	w := newOAuthWorld(t)
	w.rotate = true
	oauth := w.oauth(w.configured())
	ctx := context.Background()

	issued, err := oauth.ClientCredentials(ctx)
	if err != nil {
		t.Fatal(err)
	}
	issued.ClientID, issued.ClientSecret = w.clientID, w.clientSecret
	issued.ExpiresAt = time.Now().Add(30 * time.Second)

	var stored []client.TokenSet
	source := oauth.TokenSource(*issued, func(_ context.Context, token client.TokenSet) error {
		stored = append(stored, token)
		return nil
	})

	first, err := source(ctx)
	if err != nil || first == issued.AccessToken {
		t.Fatalf("expected a refreshed token, got %q, %v", first, err)
	}
	second, _ := source(ctx)
	if second != first || len(stored) != 1 || stored[0].AccessToken != first || stored[0].RefreshToken == issued.RefreshToken {
		t.Fatalf("expected one refresh reported, got %q and %+v", second, stored)
	}

	c := client.Web(w.resourceURL, client.WithHTTPClient(w.httpClient()), client.WithTokenSource(source))
	if _, err := c.Tools(ctx); err != nil {
		t.Fatalf("expected the refreshed token to authorize, got %v", err)
	}

	fresh := oauth.TokenSource(client.TokenSet{AccessToken: "still-good", ExpiresAt: time.Now().Add(time.Hour)}, nil)
	if token, _ := fresh(ctx); token != "still-good" {
		t.Fatalf("expected the unexpired token, got %q", token)
	}
}

func TestScopePrecedence(t *testing.T) {
	w := newOAuthWorld(t)
	ctx := context.Background()
	scope := func(config client.OAuthConfig, options ...client.OAuthOption) string {
		t.Helper()
		config.ClientID, config.RedirectURI = "c", "https://app.example.com/callback"
		authorization, err := w.oauth(config, options...).Authorize(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		return authorization.Pending.Scope
	}

	if got := scope(client.OAuthConfig{Scope: "configured"}, client.WithChallengeScope("challenged")); got != "challenged" {
		t.Fatalf("the challenge comes first, got %q", got)
	}
	if got := scope(client.OAuthConfig{Scope: "configured extra"}); got != "configured extra" {
		t.Fatalf("then the configuration, without offline_access, got %q", got)
	}
	if got := scope(client.OAuthConfig{}); got != "mcp:read mcp:write offline_access" {
		t.Fatalf("then the resource's scopes with offline_access, got %q", got)
	}

	w.set(func(w *oauthWorld) {
		delete(w.prm, "scopes_supported")
		w.metadata["scopes_supported"] = []any{"mcp:read"}
	})
	if got := scope(client.OAuthConfig{}); got != "mcp:use" {
		t.Fatalf("then mcp:use, got %q", got)
	}
}

func TestPKCEWithS256IsRequired(t *testing.T) {
	for name, methods := range map[string]any{
		"none advertised": nil,
		"only plain":      []any{"plain"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newOAuthWorld(t)
			if methods == nil {
				delete(w.metadata, "code_challenge_methods_supported")
			} else {
				w.metadata["code_challenge_methods_supported"] = methods
			}

			_, err := w.oauth(w.configured()).Authorize(context.Background(), "")
			if err == nil || !contains(err.Error(), "PKCE") {
				t.Fatalf("expected a PKCE error, got %v", err)
			}
		})
	}
}

func TestARedirectURIIsRequired(t *testing.T) {
	w := newOAuthWorld(t)
	_, err := w.oauth(client.OAuthConfig{ClientID: "c"}).Authorize(context.Background(), "")
	if err == nil || err.Error() != "A redirect URI is required." {
		t.Fatalf("expected a redirect URI error, got %v", err)
	}
}

func TestTheIssuerMustMatch(t *testing.T) {
	w := newOAuthWorld(t)
	w.metadata["issuer"] = "https://other.example.com"

	_, err := w.oauth(w.configured()).Discover(context.Background())
	if err == nil || !contains(err.Error(), "Authorization server issuer [https://other.example.com] did not match the expected issuer [https://auth.example.com]") {
		t.Fatalf("expected an issuer mismatch, got %v", err)
	}
}

func TestTheResourceMustMatch(t *testing.T) {
	w := newOAuthWorld(t)
	w.prm["resource"] = "https://elsewhere.example.com/mcp"

	_, err := w.oauth(w.configured()).Discover(context.Background())
	if err == nil || !contains(err.Error(), "did not match the expected resource") {
		t.Fatalf("expected a resource mismatch, got %v", err)
	}
}

func TestItFallsBackToTheRootResourceMetadata(t *testing.T) {
	w := newOAuthWorld(t)
	w.rootPRM = maps.Clone(w.prm)
	w.rootPRM["resource"] = "https://mcp.example.com"
	w.prm = nil

	discovered, err := w.oauth(w.configured()).Discover(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if discovered.Resource != "https://mcp.example.com" || discovered.Server.Issuer != w.issuer {
		t.Fatalf("unexpected discovery %+v", discovered)
	}
}

func TestWithoutResourceMetadataTheOriginIsTheIssuer(t *testing.T) {
	w := newOAuthWorld(t)
	w.prm = nil
	w.metadata["issuer"] = "https://mcp.example.com"

	discovered, err := w.oauth(w.configured()).Discover(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if discovered.Resource != w.resourceURL || discovered.Server.Issuer != "https://mcp.example.com" {
		t.Fatalf("unexpected discovery %+v", discovered)
	}
}

func TestAnIssuerWithAPathFindsOpenIDConfiguration(t *testing.T) {
	w := newOAuthWorld(t)
	w.prm["authorization_servers"] = []any{"https://auth.example.com/tenant"}
	w.metadata["issuer"] = "https://auth.example.com/tenant"
	w.metadataPath = "/tenant/.well-known/openid-configuration"

	discovered, err := w.oauth(w.configured()).Discover(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if discovered.Server.Issuer != "https://auth.example.com/tenant" {
		t.Fatalf("unexpected discovery %+v", discovered)
	}
}

func TestMissingAuthorizationServerMetadataFails(t *testing.T) {
	w := newOAuthWorld(t)
	w.metadata = nil

	_, err := w.oauth(w.configured()).Discover(context.Background())
	if err == nil || !contains(err.Error(), "Unable to discover authorization server metadata from [https://auth.example.com]") {
		t.Fatalf("expected a discovery failure, got %v", err)
	}
}

func TestOAuthEndpointsMustUseHTTPS(t *testing.T) {
	w := newOAuthWorld(t)
	w.metadata["token_endpoint"] = "http://auth.example.com/token"

	_, err := w.oauth(w.configured()).Discover(context.Background())
	if err == nil || !contains(err.Error(), "OAuth endpoint [http://auth.example.com/token] must be served over HTTPS.") {
		t.Fatalf("expected an HTTPS error, got %v", err)
	}
}

func TestAPrivateAuthorizationServerIsRefusedForAPublicResource(t *testing.T) {
	w := newOAuthWorld(t)
	w.addresses["auth.example.com"] = []string{"10.0.0.5"}

	_, err := w.oauth(w.configured()).Discover(context.Background())
	if err == nil || !contains(err.Error(), "OAuth endpoint [https://auth.example.com] cannot use a private, internal, or unresolvable host.") {
		t.Fatalf("expected an SSRF refusal, got %v", err)
	}
}

func TestMappedAndLiteralInternalAddressesAreRefused(t *testing.T) {
	for _, address := range []string{"::ffff:127.0.0.1", "169.254.169.254", "fd00::1", "64:ff9b::a00:1", "100.64.0.1"} {
		w := newOAuthWorld(t)
		w.addresses["auth.example.com"] = []string{"93.184.216.35", address}

		if _, err := w.oauth(w.configured()).Discover(context.Background()); err == nil || !contains(err.Error(), "cannot use a private") {
			t.Fatalf("expected %s refused, got %v", address, err)
		}
	}
}

func TestAnUnresolvableHostIsRefused(t *testing.T) {
	w := newOAuthWorld(t)
	delete(w.addresses, "auth.example.com")

	if _, err := w.oauth(w.configured()).Discover(context.Background()); err == nil || !contains(err.Error(), "unresolvable host") {
		t.Fatalf("expected an unresolvable host refused, got %v", err)
	}
}

func TestAPrivateResourceMayUseAPrivateAuthorizationServer(t *testing.T) {
	w := newOAuthWorld(t)
	w.addresses["mcp.example.com"] = []string{"10.0.0.4"}
	w.addresses["auth.example.com"] = []string{"10.0.0.5"}

	if _, err := w.oauth(w.configured()).Discover(context.Background()); err != nil {
		t.Fatalf("expected a private resource to reach a private server, got %v", err)
	}
}

func TestAChallengedMetadataURLMustBeAdvertisedByTheResource(t *testing.T) {
	w := newOAuthWorld(t)
	ctx := context.Background()
	forged := "https://auth.example.com/.well-known/oauth-protected-resource/forged"

	_, err := w.oauth(w.configured(), client.WithResourceMetadataURL(forged)).Authorize(ctx, "")
	if err == nil || !contains(err.Error(), "was not advertised by the resource") {
		t.Fatalf("expected an unadvertised metadata URL refused, got %v", err)
	}
	if w.probes != 1 {
		t.Fatalf("expected one probe of the resource, got %d", w.probes)
	}

	w.set(func(w *oauthWorld) {
		w.challenge = `Bearer resource_metadata="` + forged + `"`
		w.prm = nil
	})
	if err := probeOnly(w, forged); err != nil {
		t.Fatalf("expected an advertised metadata URL accepted, got %v", err)
	}
}

// probeOnly checks only that the resource advertises metadataURL, which
// then fails on the metadata it can't fetch.
func probeOnly(w *oauthWorld, metadataURL string) error {
	_, err := w.oauth(w.configured(), client.WithResourceMetadataURL(metadataURL)).Authorize(context.Background(), "")
	if err != nil && contains(err.Error(), "was not advertised") {
		return err
	}

	return nil
}

func TestTheClientIDMetadataDocumentReplacesRegistration(t *testing.T) {
	w := newOAuthWorld(t)
	w.metadata["client_id_metadata_document_supported"] = true
	document := "https://app.example.com/mcp/oauth/linear/client-metadata.json"
	ctx := context.Background()

	authorization, err := w.oauth(client.OAuthConfig{RedirectURI: "https://app.example.com/callback"}, client.WithClientIDMetadataURL(document)).Authorize(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if authorization.Pending.ClientID != document || authorization.Pending.TokenAuthMethod != client.AuthMethodNone || len(w.registrations) != 0 {
		t.Fatalf("expected the document as the client id, got %+v and %d registrations", authorization.Pending, len(w.registrations))
	}

	for _, unusable := range []string{"http://app.example.com/doc.json", "https://app.example.com/", "https://app.test/doc.json", "https://app.example.com/doc.json?x=1", "https://10.0.0.1/doc.json"} {
		authorization, err := w.oauth(client.OAuthConfig{RedirectURI: "https://app.example.com/callback"}, client.WithClientIDMetadataURL(unusable)).Authorize(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		if authorization.Pending.ClientID != "registered-client" {
			t.Fatalf("expected %s not used, got %+v", unusable, authorization.Pending)
		}
	}
}

func TestWithoutAnyWayToRegisterItFails(t *testing.T) {
	w := newOAuthWorld(t)
	delete(w.metadata, "registration_endpoint")

	_, err := w.oauth(client.OAuthConfig{RedirectURI: "https://app.example.com/callback"}).Authorize(context.Background(), "")
	if err == nil || !contains(err.Error(), "does not support dynamic client registration") {
		t.Fatalf("expected a registration error, got %v", err)
	}
}

func TestTokenSetsEncodeToJSON(t *testing.T) {
	token := client.TokenSet{AccessToken: "a", RefreshToken: "r", ExpiresAt: time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC), ClientID: "c"}

	encoded, err := json.Marshal(token)
	if err != nil {
		t.Fatal(err)
	}
	var decoded client.TokenSet
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded != token || contains(string(encoded), "client_secret") {
		t.Fatalf("unexpected round trip %s", encoded)
	}
	if !(client.TokenSet{ExpiresAt: time.Now().Add(-time.Second)}).Expired(0) || (client.TokenSet{}).Expired(time.Hour) {
		t.Fatal("unexpected expiry")
	}
}
