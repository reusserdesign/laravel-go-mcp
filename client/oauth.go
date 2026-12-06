package client

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// OAuthConfig is how a client gets access tokens from a server's
// authorization server. Every field is optional: without a ClientID, the
// client registers itself, through a client ID metadata document or dynamic
// client registration.
type OAuthConfig struct {
	ClientID     string
	ClientSecret string
	// Scope is the scope to ask for, separated by spaces. It defaults to the
	// scope a 401 challenge asks for, then the scopes the resource supports,
	// then mcp:use.
	Scope string
	// RedirectURI is where the authorization server sends the user back. It
	// defaults to the callback route of [OAuthRoutes] for a named client.
	RedirectURI string
}

// The ways a client authenticates to a token endpoint.
const (
	// AuthMethodNone sends only the client_id, for a public client.
	AuthMethodNone = "none"
	// AuthMethodClientSecretBasic sends the credentials with HTTP Basic
	// authentication.
	AuthMethodClientSecretBasic = "client_secret_basic"
	// AuthMethodClientSecretPost sends the credentials in the form.
	AuthMethodClientSecretPost = "client_secret_post"
)

// TokenSet is the tokens an authorization server issued, with the client
// credentials needed to refresh them. Store it to call the server later; it
// encodes to JSON.
type TokenSet struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token,omitzero"`
	// ExpiresAt is when the access token expires, or zero when the server
	// didn't say.
	ExpiresAt time.Time `json:"expires_at,omitzero"`
	TokenType string    `json:"token_type,omitzero"`
	Scope     string    `json:"scope,omitzero"`
	// ClientID, ClientSecret, and TokenEndpointAuthMethod are the client
	// credentials the tokens were issued to, which a refresh needs.
	ClientID                string `json:"client_id,omitzero"`
	ClientSecret            string `json:"client_secret,omitzero"`
	TokenEndpointAuthMethod string `json:"token_endpoint_auth_method,omitzero"`
}

// Expired reports whether the access token expires within leeway of now.
func (t TokenSet) Expired(leeway time.Duration) bool {
	return !t.ExpiresAt.IsZero() && !time.Now().Add(leeway).Before(t.ExpiresAt)
}

func tokenSetFrom(data map[string]any) TokenSet {
	token := TokenSet{TokenType: "Bearer"}
	token.AccessToken, _ = data["access_token"].(string)
	token.RefreshToken, _ = data["refresh_token"].(string)
	if kind, ok := data["token_type"].(string); ok && kind != "" {
		token.TokenType = kind
	}
	token.Scope, _ = data["scope"].(string)

	var seconds float64
	switch value := data["expires_in"].(type) {
	case float64:
		seconds = value
	case string:
		seconds, _ = strconv.ParseFloat(value, 64)
	}
	if _, present := data["expires_in"]; present {
		token.ExpiresAt = time.Now().Add(time.Duration(seconds) * time.Second)
	}

	return token
}

// PendingAuthorization is what an authorization started by
// [OAuthClient.Authorize] needs to finish: keep it, such as in the user's
// session, until the authorization server sends the user back. It encodes to
// JSON. It holds the PKCE verifier and maybe a client secret, so never send
// it to the browser.
type PendingAuthorization struct {
	State           string `json:"state"`
	Verifier        string `json:"verifier"`
	ClientID        string `json:"client_id"`
	ClientSecret    string `json:"client_secret,omitzero"`
	TokenEndpoint   string `json:"token_endpoint"`
	TokenAuthMethod string `json:"token_auth_method"`
	RedirectURI     string `json:"redirect_uri"`
	ReturnTo        string `json:"return_to,omitzero"`
	Scope           string `json:"scope,omitzero"`
	Resource        string `json:"resource,omitzero"`
	Issuer          string `json:"issuer"`
	IssSupported    bool   `json:"iss_supported,omitzero"`
}

// Authorization is an authorization in progress: send the user to URL, and
// keep Pending for when they come back.
type Authorization struct {
	URL     string
	Pending PendingAuthorization
}

// OAuthClient gets access tokens for one MCP server from its authorization
// server: by the authorization code flow with PKCE for a user, or the client
// credentials flow for the application itself. It discovers the
// authorization server from the server's protected resource metadata, and
// refuses endpoints that aren't HTTPS, outside localhost, or that sit on
// private networks the server doesn't.
type OAuthClient struct {
	config              OAuthConfig
	resourceURL         string
	resourceMetadataURL string
	challengeScope      string
	clientIDMetadataURL string
	resourceHeaders     map[string]string
	requestedScope      string
	clientName          string
	discovery           *discovery

	mu         sync.Mutex
	discovered *Discovery
}

// OAuthOption configures an [OAuthClient].
type OAuthOption func(o *oauthOptions)

type oauthOptions struct {
	resourceMetadataURL string
	challengeScope      string
	clientIDMetadataURL string
	resourceHeaders     map[string]string
	httpClient          *http.Client
	resolver            Resolver
}

// WithResourceMetadataURL reads the protected resource metadata at url, as a
// 401's challenge named it, rather than at the well-known location. The
// resource must advertise it too.
func WithResourceMetadataURL(url string) OAuthOption {
	return func(o *oauthOptions) { o.resourceMetadataURL = url }
}

// WithChallengeScope asks for the scope a 401 or 403 challenge named, adding
// to the scope asked for before.
func WithChallengeScope(scope string) OAuthOption {
	return func(o *oauthOptions) { o.challengeScope = scope }
}

// WithClientIDMetadataURL identifies the client by the client ID metadata
// document at url, an https URL with a path, when the authorization server
// supports such documents and no ClientID is configured.
func WithClientIDMetadataURL(url string) OAuthOption {
	return func(o *oauthOptions) { o.clientIDMetadataURL = url }
}

// WithResourceHeaders sends headers with the request that checks the
// resource advertises its metadata URL, such as headers a gateway needs.
func WithResourceHeaders(headers map[string]string) OAuthOption {
	return func(o *oauthOptions) { o.resourceHeaders = maps.Clone(headers) }
}

// WithOAuthHTTPClient sends OAuth requests through client, which may set its
// own transport, such as for tests. Redirects are never followed.
func WithOAuthHTTPClient(client *http.Client) OAuthOption {
	return func(o *oauthOptions) { o.httpClient = client }
}

// WithResolver looks hosts up with resolver when checking that OAuth
// endpoints aren't on private networks.
func WithResolver(resolver Resolver) OAuthOption {
	return func(o *oauthOptions) { o.resolver = resolver }
}

// NewOAuthClient returns an OAuth client for the MCP server at resourceURL.
func NewOAuthClient(resourceURL string, config OAuthConfig, options ...OAuthOption) *OAuthClient {
	var o oauthOptions
	for _, option := range options {
		option(&o)
	}
	if before, _, found := strings.Cut(resourceURL, "#"); found {
		resourceURL = before
	}

	return &OAuthClient{
		config:              config,
		resourceURL:         resourceURL,
		resourceMetadataURL: o.resourceMetadataURL,
		challengeScope:      o.challengeScope,
		clientIDMetadataURL: o.clientIDMetadataURL,
		resourceHeaders:     o.resourceHeaders,
		discovery:           newDiscovery(o.httpClient, o.resolver),
	}
}

// Discover finds the server's authorization server, once.
func (o *OAuthClient) Discover(ctx context.Context) (*Discovery, error) {
	o.mu.Lock()
	defer o.mu.Unlock()

	if o.discovered != nil {
		return o.discovered, nil
	}
	discovered, err := o.discovery.discover(ctx, o.resourceURL, o.resourceMetadataURL)
	if err != nil {
		return nil, err
	}
	o.discovered = discovered

	return discovered, nil
}

// Authorize starts the authorization code flow: it registers the client if
// it has no ClientID, and returns the URL to send the user to, with what
// [OAuthClient.Exchange] needs when they come back. returnTo is kept for
// the application, such as the page to show afterward.
func (o *OAuthClient) Authorize(ctx context.Context, returnTo string) (*Authorization, error) {
	if o.resourceMetadataURL != "" {
		if err := o.discovery.requireAdvertised(ctx, o.resourceURL, o.resourceMetadataURL, o.resourceHeaders); err != nil {
			return nil, err
		}
	}

	discovered, err := o.Discover(ctx)
	if err != nil {
		return nil, err
	}
	metadata := discovered.Server
	if len(metadata.CodeChallengeMethodsSupported) == 0 {
		return nil, oauthErrorf("The authorization server metadata does not advertise [code_challenge_methods_supported], so it does not support the required PKCE.")
	}
	if !slices.Contains(metadata.CodeChallengeMethodsSupported, "S256") {
		return nil, oauthErrorf("The authorization server does not support the required S256 PKCE method.")
	}
	if o.config.RedirectURI == "" {
		return nil, oauthErrorf("A redirect URI is required.")
	}

	clientID, clientSecret := o.config.ClientID, o.config.ClientSecret
	authMethod := ""
	if clientID == "" {
		registration, err := o.registration(ctx, metadata)
		if err != nil {
			return nil, err
		}
		clientID, clientSecret, authMethod = registration.ClientID, registration.ClientSecret, registration.TokenEndpointAuthMethod
	}
	if authMethod == "" {
		authMethod = resolveTokenAuthMethod(metadata, clientSecret)
	}

	scope := o.authorizationScope(discovered)
	verifier, challenge, err := pkce()
	if err != nil {
		return nil, err
	}
	state, err := randomString(40)
	if err != nil {
		return nil, err
	}

	pending := PendingAuthorization{
		State:           state,
		Verifier:        verifier,
		ClientID:        clientID,
		ClientSecret:    clientSecret,
		TokenEndpoint:   metadata.TokenEndpoint,
		TokenAuthMethod: authMethod,
		RedirectURI:     o.config.RedirectURI,
		ReturnTo:        returnTo,
		Scope:           scope,
		Resource:        discovered.Resource,
		Issuer:          metadata.Issuer,
		IssSupported:    metadata.AuthorizationResponseIssParameterSupported,
	}

	endpoint, err := url.Parse(metadata.AuthorizationEndpoint)
	if err != nil {
		return nil, &OAuthError{Message: fmt.Sprintf("Unable to parse URL [%s] during OAuth discovery.", metadata.AuthorizationEndpoint), Err: err}
	}
	query := endpoint.Query()
	for key, value := range map[string]string{
		"response_type":         "code",
		"client_id":             clientID,
		"redirect_uri":          o.config.RedirectURI,
		"state":                 state,
		"code_challenge":        challenge,
		"code_challenge_method": "S256",
		"scope":                 scope,
		"resource":              discovered.Resource,
	} {
		if value != "" {
			query.Set(key, value)
		}
	}
	endpoint.RawQuery = query.Encode()

	return &Authorization{URL: endpoint.String(), Pending: pending}, nil
}

// ClientRegistration is a client registered with an authorization server.
type ClientRegistration struct {
	ClientID                string
	ClientSecret            string
	TokenEndpointAuthMethod string
}

// registration identifies the client: by its client ID metadata document
// when the authorization server supports one, otherwise by registering it.
func (o *OAuthClient) registration(ctx context.Context, metadata AuthServerMetadata) (ClientRegistration, error) {
	if o.usesClientIDMetadataDocument(metadata) {
		return ClientRegistration{ClientID: o.clientIDMetadataURL}, nil
	}
	if metadata.RegistrationEndpoint == "" {
		return ClientRegistration{}, oauthErrorf("No client_id was configured, no https client ID metadata document URL is available, and the authorization server does not support dynamic client registration.")
	}

	discovered, err := o.Discover(ctx)
	if err != nil {
		return ClientRegistration{}, err
	}
	body := map[string]any{
		"client_name":                "Laravel MCP Client",
		"redirect_uris":              []string{o.config.RedirectURI},
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": resolveTokenAuthMethod(metadata, "confidential"),
		"application_type":           applicationType(o.config.RedirectURI),
	}
	if scope := o.authorizationScope(discovered); scope != "" {
		body["scope"] = scope
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return ClientRegistration{}, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, metadata.RegistrationEndpoint, strings.NewReader(string(encoded)))
	if err != nil {
		return ClientRegistration{}, &OAuthError{Message: "Dynamic client registration failed: " + err.Error(), Err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	status, data, err := o.discovery.do(req)
	if err != nil {
		return ClientRegistration{}, err
	}
	if status < 200 || status >= 300 {
		return ClientRegistration{}, oauthErrorf("Dynamic client registration failed with status [%d].", status)
	}
	clientID, _ := data["client_id"].(string)
	if clientID == "" {
		return ClientRegistration{}, oauthErrorf("Dynamic client registration response did not include a client_id.")
	}
	secret, _ := data["client_secret"].(string)
	method, _ := data["token_endpoint_auth_method"].(string)
	if !validAuthMethod(method) {
		method = ""
	}

	return ClientRegistration{ClientID: clientID, ClientSecret: secret, TokenEndpointAuthMethod: method}, nil
}

var reservedNames = regexp.MustCompile(`\.(test|local|localhost|internal|invalid|example)$`)

func (o *OAuthClient) usesClientIDMetadataDocument(metadata AuthServerMetadata) bool {
	if !metadata.ClientIDMetadataDocumentSupported || o.clientIDMetadataURL == "" {
		return false
	}
	parsed, err := url.Parse(o.clientIDMetadataURL)
	if err != nil || parsed.Scheme != "https" || parsed.Path == "" || parsed.Path == "/" {
		return false
	}
	if parsed.Fragment != "" || parsed.RawQuery != "" || strings.ContainsAny(o.clientIDMetadataURL, "?#") {
		return false
	}

	host := normalizedHost(parsed.Hostname())
	if host == "" || host == "localhost" || reservedNames.MatchString(host) {
		return false
	}
	if !isIPAddress(host) {
		return true
	}

	return isPublicAddress(host)
}

// Exchange finishes the authorization code flow with the query the
// authorization server sent the user back with: it checks the state and the
// issuer, then exchanges the code for tokens.
func (o *OAuthClient) Exchange(ctx context.Context, pending PendingAuthorization, query url.Values) (*TokenSet, error) {
	code, err := o.validateCallback(pending, query)
	if err != nil {
		return nil, err
	}

	return o.exchangeCode(ctx, pending, code)
}

func (o *OAuthClient) validateCallback(pending PendingAuthorization, query url.Values) (string, error) {
	if failure := query.Get("error"); failure != "" {
		if description := query.Get("error_description"); description != "" {
			return "", oauthErrorf("The authorization server returned an error [%s]: %s", failure, description)
		}
		return "", oauthErrorf("The authorization server returned an error [%s].", failure)
	}
	code := query.Get("code")
	if code == "" {
		return "", oauthErrorf("The OAuth callback did not include an authorization code.")
	}
	if pending.State == "" || !equal(pending.State, query.Get("state")) {
		return "", oauthErrorf("The OAuth state parameter did not match. Possible CSRF attempt.")
	}

	if iss, sent := query["iss"]; sent && len(iss) > 0 {
		if pending.Issuer == "" || !equal(pending.Issuer, iss[0]) {
			return "", oauthErrorf("The OAuth issuer (iss) parameter did not match the expected issuer. Possible mix-up attack.")
		}
	} else if pending.IssSupported {
		return "", oauthErrorf("The authorization response is missing the required iss parameter.")
	}

	return code, nil
}

func (o *OAuthClient) exchangeCode(ctx context.Context, pending PendingAuthorization, code string) (*TokenSet, error) {
	if err := o.discovery.requireFetchable(ctx, pending.TokenEndpoint, o.resourceURL); err != nil {
		return nil, err
	}
	method := pending.TokenAuthMethod
	if !validAuthMethod(method) {
		method = AuthMethodClientSecretPost
	}
	resource := pending.Resource
	if resource == "" {
		resource = o.resourceURL
	}

	token, err := o.requestToken(ctx, pending.TokenEndpoint, map[string]string{
		"grant_type":    "authorization_code",
		"code":          code,
		"redirect_uri":  pending.RedirectURI,
		"code_verifier": pending.Verifier,
		"resource":      resource,
	}, pending.ClientID, pending.ClientSecret, method)
	if err != nil {
		return nil, err
	}
	token.ClientID, token.ClientSecret, token.TokenEndpointAuthMethod = pending.ClientID, pending.ClientSecret, method

	return token, nil
}

// Refresh exchanges the token's refresh token for new tokens, with the
// client credentials it was issued to, or the configured ones. The new
// tokens keep the refresh token when the server doesn't rotate it.
func (o *OAuthClient) Refresh(ctx context.Context, token TokenSet) (*TokenSet, error) {
	if token.RefreshToken == "" {
		return nil, oauthErrorf("The token set has no refresh token.")
	}
	discovered, err := o.Discover(ctx)
	if err != nil {
		return nil, err
	}

	clientID := cmp.Or(token.ClientID, o.config.ClientID)
	clientSecret := cmp.Or(token.ClientSecret, o.config.ClientSecret)
	method := token.TokenEndpointAuthMethod
	if !validAuthMethod(method) {
		method = resolveTokenAuthMethod(discovered.Server, clientSecret)
	}

	refreshed, err := o.requestToken(ctx, discovered.Server.TokenEndpoint, map[string]string{
		"grant_type":    "refresh_token",
		"refresh_token": token.RefreshToken,
		"scope":         o.config.Scope,
		"resource":      discovered.Resource,
	}, clientID, clientSecret, method)
	if err != nil {
		return nil, err
	}
	if refreshed.RefreshToken == "" {
		refreshed.RefreshToken = token.RefreshToken
	}
	refreshed.ClientID, refreshed.ClientSecret, refreshed.TokenEndpointAuthMethod = clientID, clientSecret, method

	return refreshed, nil
}

// ClientCredentials gets a token for the application itself, by the client
// credentials grant, which needs a configured ClientID.
func (o *OAuthClient) ClientCredentials(ctx context.Context) (*TokenSet, error) {
	if o.config.ClientID == "" {
		return nil, oauthErrorf("A client_id is required for the client_credentials grant.")
	}
	discovered, err := o.Discover(ctx)
	if err != nil {
		return nil, err
	}

	return o.requestToken(ctx, discovered.Server.TokenEndpoint, map[string]string{
		"grant_type": "client_credentials",
		"scope":      o.resolveScope(discovered),
		"resource":   discovered.Resource,
	}, o.config.ClientID, o.config.ClientSecret, resolveTokenAuthMethod(discovered.Server, o.config.ClientSecret))
}

// TokenSource returns the token's access token for each request, first
// refreshing it when it expires within a minute and has a refresh token, and
// passing the new tokens to onRefresh, such as to store them. onRefresh may
// be nil.
func (o *OAuthClient) TokenSource(token TokenSet, onRefresh func(ctx context.Context, token TokenSet) error) TokenSource {
	var mu sync.Mutex
	current := token

	return func(ctx context.Context) (string, error) {
		mu.Lock()
		defer mu.Unlock()

		if !current.Expired(time.Minute) || current.RefreshToken == "" {
			return current.AccessToken, nil
		}
		refreshed, err := o.Refresh(ctx, current)
		if err != nil {
			return "", err
		}
		if onRefresh != nil {
			if err := onRefresh(ctx, *refreshed); err != nil {
				return "", err
			}
		}
		current = *refreshed

		return current.AccessToken, nil
	}
}

func (o *OAuthClient) requestToken(ctx context.Context, endpoint string, params map[string]string, clientID, clientSecret, method string) (*TokenSet, error) {
	form := url.Values{}
	for key, value := range params {
		if value != "" {
			form.Set(key, value)
		}
	}
	switch method {
	case AuthMethodClientSecretPost:
		form.Set("client_id", clientID)
		if clientSecret != "" {
			form.Set("client_secret", clientSecret)
		}
	case AuthMethodNone:
		form.Set("client_id", clientID)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, &OAuthError{Message: fmt.Sprintf("Token request to [%s] failed: %v", endpoint, err), Err: err}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if method == AuthMethodClientSecretBasic {
		req.SetBasicAuth(clientID, clientSecret)
	}

	status, data, err := o.discovery.do(req)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		return nil, oauthErrorf("Token request to [%s] failed with status [%d].", endpoint, status)
	}
	if access, _ := data["access_token"].(string); access == "" {
		return nil, oauthErrorf("The token response did not include an access_token.")
	}
	token := tokenSetFrom(data)

	return &token, nil
}

// resolveScope is the scope to ask for: the challenge's, the configured
// one, the resource's supported scopes, or mcp:use.
func (o *OAuthClient) resolveScope(discovered *Discovery) string {
	supported := strings.TrimSpace(strings.Join(discovered.ScopesSupported, " "))
	switch {
	case strings.TrimSpace(o.challengeScope) != "":
		return o.challengeScope
	case strings.TrimSpace(o.config.Scope) != "":
		return o.config.Scope
	case supported != "":
		return supported
	}

	return "mcp:use"
}

// authorizationScope is the scope to authorize: for a challenge, the scope
// asked for before plus the challenge's, and offline_access, for a refresh
// token, when no scope is configured and the authorization server supports
// it.
func (o *OAuthClient) authorizationScope(discovered *Discovery) string {
	scopes := strings.Fields(o.resolveScope(discovered))
	if strings.TrimSpace(o.challengeScope) != "" {
		scopes = append(strings.Fields(o.requestedScope), scopes...)
	}
	if len(scopes) > 0 && strings.TrimSpace(o.config.Scope) == "" && slices.Contains(discovered.Server.ScopesSupported, "offline_access") {
		scopes = append(scopes, "offline_access")
	}

	var unique []string
	for _, scope := range scopes {
		if !slices.Contains(unique, scope) {
			unique = append(unique, scope)
		}
	}

	return strings.Join(unique, " ")
}

func resolveTokenAuthMethod(metadata AuthServerMetadata, clientSecret string) string {
	if strings.TrimSpace(clientSecret) == "" {
		return AuthMethodNone
	}
	supported := metadata.TokenEndpointAuthMethodsSupported
	if len(supported) > 0 && !slices.Contains(supported, AuthMethodClientSecretPost) && slices.Contains(supported, AuthMethodClientSecretBasic) {
		return AuthMethodClientSecretBasic
	}

	return AuthMethodClientSecretPost
}

func validAuthMethod(method string) bool {
	return method == AuthMethodNone || method == AuthMethodClientSecretBasic || method == AuthMethodClientSecretPost
}

func applicationType(redirectURI string) string {
	if parsed, err := url.Parse(redirectURI); err == nil && isLocalhost(parsed.Hostname()) {
		return "native"
	}

	return "web"
}

// pkce is a PKCE verifier and its S256 challenge.
func pkce() (string, string, error) {
	random := make([]byte, 64)
	if _, err := rand.Read(random); err != nil {
		return "", "", err
	}
	verifier := base64.RawURLEncoding.EncodeToString(random)
	sum := sha256.Sum256([]byte(verifier))

	return verifier, base64.RawURLEncoding.EncodeToString(sum[:]), nil
}

// randomString is length random letters and digits.
func randomString(length int) (string, error) {
	var text strings.Builder
	for text.Len() < length {
		text.WriteString(rand.Text())
	}

	return text.String()[:length], nil
}
