package client

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// Resolver looks up the IP addresses of a host, for checking that OAuth
// endpoints aren't on private networks. Tests may pass their own through
// [WithResolver].
type Resolver func(ctx context.Context, host string) ([]string, error)

// AuthServerMetadata is what an authorization server publishes about itself
// (RFC 8414).
type AuthServerMetadata struct {
	Issuer                                     string
	AuthorizationEndpoint                      string
	TokenEndpoint                              string
	RegistrationEndpoint                       string
	CodeChallengeMethodsSupported              []string
	AuthorizationResponseIssParameterSupported bool
	TokenEndpointAuthMethodsSupported          []string
	ClientIDMetadataDocumentSupported          bool
	ScopesSupported                            []string
}

func authServerMetadataFrom(data map[string]any) (AuthServerMetadata, error) {
	authorization, _ := data["authorization_endpoint"].(string)
	token, _ := data["token_endpoint"].(string)
	if authorization == "" || token == "" {
		return AuthServerMetadata{}, oauthErrorf("Authorization server metadata is missing required endpoints.")
	}
	issuer, _ := data["issuer"].(string)
	registration, _ := data["registration_endpoint"].(string)
	issSupported, _ := data["authorization_response_iss_parameter_supported"].(bool)
	cimdSupported, _ := data["client_id_metadata_document_supported"].(bool)

	return AuthServerMetadata{
		Issuer:                        issuer,
		AuthorizationEndpoint:         authorization,
		TokenEndpoint:                 token,
		RegistrationEndpoint:          registration,
		CodeChallengeMethodsSupported: stringsOf(data["code_challenge_methods_supported"]),
		AuthorizationResponseIssParameterSupported: issSupported,
		TokenEndpointAuthMethodsSupported:          stringsOf(data["token_endpoint_auth_methods_supported"]),
		ClientIDMetadataDocumentSupported:          cimdSupported,
		ScopesSupported:                            stringsOf(data["scopes_supported"]),
	}, nil
}

// stringsOf reads a list of strings, or a single string as a list of one.
func stringsOf(value any) []string {
	if text, ok := value.(string); ok {
		return []string{text}
	}

	return stringList(value)
}

// Discovery is what OAuth discovery found for a protected resource: its
// authorization server, the scopes it supports, and its identifier.
type Discovery struct {
	Server          AuthServerMetadata
	ScopesSupported []string
	// Resource is the resource identifier tokens are requested for.
	Resource string
}

// discovery finds a resource's authorization server, refusing endpoints that
// aren't HTTPS or that sit on private networks the resource doesn't.
type discovery struct {
	client   *http.Client
	resolver Resolver

	mu       sync.Mutex
	resolved map[string][]string
}

const maxOAuthResponse = 1 << 20

func newDiscovery(client *http.Client, resolver Resolver) *discovery {
	if client == nil {
		client = http.DefaultClient
	}

	return &discovery{client: client, resolver: resolver, resolved: map[string][]string{}}
}

func (d *discovery) discover(ctx context.Context, resourceURL, resourceMetadataURL string) (*Discovery, error) {
	explicit := resourceMetadataURL != ""
	metadataURL := resourceMetadataURL
	if !explicit {
		var err error
		if metadataURL, err = wellKnown(resourceURL, "oauth-protected-resource"); err != nil {
			return nil, err
		}
	}

	if err := d.requireFetchable(ctx, metadataURL, resourceURL); err != nil {
		return nil, err
	}
	resourceMetadata, err := d.fetchResourceMetadata(ctx, metadataURL, explicit)
	if err != nil {
		return nil, err
	}
	if resource, ok := resourceMetadata["resource"].(string); ok && !equal(resource, resourceURL) {
		return nil, oauthErrorf("Protected resource metadata resource [%s] did not match the expected resource [%s].", resource, resourceURL)
	}
	if len(resourceMetadata) == 0 && !explicit {
		if resourceMetadata, err = d.fetchRootResourceMetadata(ctx, resourceURL); err != nil {
			return nil, err
		}
	}

	issuer := issuerFrom(resourceMetadata)
	if issuer == "" {
		if issuer, err = origin(resourceURL); err != nil {
			return nil, err
		}
	}
	if err := requireSecure(issuer); err != nil {
		return nil, err
	}
	if err := d.requireNotInternal(ctx, issuer, resourceURL, true); err != nil {
		return nil, err
	}

	server, err := d.fetchServerMetadata(ctx, issuer)
	if err != nil {
		return nil, err
	}
	if !equal(issuer, server.Issuer) {
		return nil, oauthErrorf("Authorization server issuer [%s] did not match the expected issuer [%s].", server.Issuer, issuer)
	}

	checks := []func() error{
		func() error { return requireSecure(server.AuthorizationEndpoint) },
		func() error { return requireSecure(server.TokenEndpoint) },
		func() error { return d.requireNotInternal(ctx, server.AuthorizationEndpoint, resourceURL, false) },
		func() error { return d.requireNotInternal(ctx, server.TokenEndpoint, resourceURL, true) },
	}
	if server.RegistrationEndpoint != "" {
		checks = append(checks,
			func() error { return requireSecure(server.RegistrationEndpoint) },
			func() error { return d.requireNotInternal(ctx, server.RegistrationEndpoint, resourceURL, true) },
		)
	}
	for _, check := range checks {
		if err := check(); err != nil {
			return nil, err
		}
	}

	resource, ok := resourceMetadata["resource"].(string)
	if !ok {
		resource = resourceURL
	}

	return &Discovery{Server: server, ScopesSupported: stringsOf(resourceMetadata["scopes_supported"]), Resource: resource}, nil
}

// requireAdvertised checks that the resource itself points to the metadata
// URL a challenge named, so a forged challenge can't send the client to
// another authorization server: by the well-known location, or by its own
// WWW-Authenticate header when probed without credentials.
func (d *discovery) requireAdvertised(ctx context.Context, resourceURL, metadataURL string, headers map[string]string) error {
	if err := d.requireFetchable(ctx, metadataURL, resourceURL); err != nil {
		return err
	}
	if known, err := wellKnown(resourceURL, "oauth-protected-resource"); err == nil && metadataURL == known {
		return nil
	}
	if err := d.requireFetchable(ctx, resourceURL, resourceURL); err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, resourceURL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	if err != nil {
		return &OAuthError{Message: fmt.Sprintf("Unable to reach the resource [%s] to verify its protected resource metadata.", resourceURL), Err: err}
	}
	for name, value := range headers {
		lower := strings.ToLower(name)
		if lower == "authorization" || strings.HasPrefix(lower, "mcp-") {
			continue
		}
		req.Header.Set(name, value)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")

	client := d.pinned(func(r *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("stopped after 5 redirects")
		}
		return d.requireFetchable(r.Context(), r.URL.String(), resourceURL)
	})
	res, err := client.Do(req)
	if err != nil {
		return &OAuthError{Message: fmt.Sprintf("Unable to reach the resource [%s] to verify its protected resource metadata.", resourceURL), Err: err}
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, maxOAuthResponse))
	res.Body.Close()

	advertised := ParseChallenge(res.Header.Get("WWW-Authenticate")).ResourceMetadataURL
	if (res.StatusCode != http.StatusUnauthorized && res.StatusCode != http.StatusForbidden) || advertised == "" || !equal(advertised, metadataURL) {
		return oauthErrorf("The protected resource metadata URL [%s] was not advertised by the resource [%s].", metadataURL, resourceURL)
	}

	return nil
}

func (d *discovery) fetchResourceMetadata(ctx context.Context, metadataURL string, explicit bool) (map[string]any, error) {
	status, data, err := d.getJSON(ctx, metadataURL)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		if explicit {
			return nil, oauthErrorf("Protected resource metadata request to [%s] failed with status [%d].", metadataURL, status)
		}
		return map[string]any{}, nil
	}
	if data == nil {
		if explicit {
			return nil, oauthErrorf("Protected resource metadata at [%s] did not return a valid JSON object.", metadataURL)
		}
		return map[string]any{}, nil
	}

	return data, nil
}

// fetchRootResourceMetadata reads the metadata at the origin's well-known
// location, for a resource on a path whose own location has none, when it
// describes the resource or the whole origin.
func (d *discovery) fetchRootResourceMetadata(ctx context.Context, resourceURL string) (map[string]any, error) {
	root, err := origin(resourceURL)
	if err != nil {
		return nil, err
	}
	metadataURL := root + "/.well-known/oauth-protected-resource"
	if known, _ := wellKnown(resourceURL, "oauth-protected-resource"); known == metadataURL {
		return map[string]any{}, nil
	}
	if err := d.requireFetchable(ctx, metadataURL, resourceURL); err != nil {
		return nil, err
	}

	metadata, err := d.fetchResourceMetadata(ctx, metadataURL, false)
	if err != nil {
		return nil, err
	}
	resource, ok := metadata["resource"].(string)
	if !ok || resource == resourceURL || resource == root || resource == root+"/" {
		return metadata, nil
	}

	return map[string]any{}, nil
}

func issuerFrom(resourceMetadata map[string]any) string {
	servers, ok := resourceMetadata["authorization_servers"].([]any)
	if !ok || len(servers) == 0 {
		return ""
	}

	return fmt.Sprint(servers[0])
}

func (d *discovery) fetchServerMetadata(ctx context.Context, issuer string) (AuthServerMetadata, error) {
	candidates, err := metadataURLs(issuer)
	if err != nil {
		return AuthServerMetadata{}, err
	}
	for _, candidate := range candidates {
		status, data, err := d.getJSON(ctx, candidate)
		if err != nil {
			return AuthServerMetadata{}, err
		}
		if status < 200 || status >= 300 || data == nil {
			continue
		}

		return authServerMetadataFrom(data)
	}

	return AuthServerMetadata{}, oauthErrorf("Unable to discover authorization server metadata from [%s].", issuer)
}

// metadataURLs are where an issuer's metadata may be: RFC 8414's location,
// then OpenID Connect's, with the issuer's path inserted or appended.
func metadataURLs(issuer string) ([]string, error) {
	parsed, err := parseURL(issuer)
	if err != nil {
		return nil, err
	}
	root := parsed.Scheme + "://" + parsed.Host
	path := strings.TrimRight(parsed.EscapedPath(), "/")
	if path == "" {
		return []string{
			root + "/.well-known/oauth-authorization-server",
			root + "/.well-known/openid-configuration",
		}, nil
	}

	return []string{
		root + "/.well-known/oauth-authorization-server" + path,
		root + "/.well-known/openid-configuration" + path,
		root + path + "/.well-known/openid-configuration",
	}, nil
}

// getJSON GETs url, returning its status and its body when it's a JSON
// object.
func (d *discovery) getJSON(ctx context.Context, target string) (int, map[string]any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return 0, nil, &OAuthError{Message: fmt.Sprintf("OAuth request to [%s] failed: %v", target, err), Err: err}
	}
	req.Header.Set("Accept", "application/json")

	return d.do(req)
}

// do sends an OAuth request without following redirects, reading at most
// 1 MiB of the response.
func (d *discovery) do(req *http.Request) (int, map[string]any, error) {
	res, err := d.pinned(nil).Do(req)
	if err != nil {
		return 0, nil, &OAuthError{Message: fmt.Sprintf("OAuth request to [%s] failed: %v", req.URL, err), Err: err}
	}
	defer res.Body.Close()

	body, err := io.ReadAll(io.LimitReader(res.Body, maxOAuthResponse+1))
	if err != nil {
		return 0, nil, &OAuthError{Message: fmt.Sprintf("OAuth request to [%s] failed: %v", req.URL, err), Err: err}
	}
	if len(body) > maxOAuthResponse {
		return 0, nil, oauthErrorf("The response from [%s] is larger than %d bytes.", req.URL, maxOAuthResponse)
	}

	var data map[string]any
	if json.Unmarshal(bytes.TrimSpace(body), &data) != nil {
		data = nil
	}

	return res.StatusCode, data, nil
}

// pinned is the HTTP client for OAuth requests: a 5 second timeout, no
// redirects unless checkRedirect allows them, and connections to the
// addresses the host checks resolved, so DNS can't change them in between.
func (d *discovery) pinned(checkRedirect func(*http.Request, []*http.Request) error) *http.Client {
	client := *d.client
	client.Timeout = 5 * time.Second
	if checkRedirect == nil {
		checkRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	client.CheckRedirect = checkRedirect

	var base *http.Transport
	switch transport := client.Transport.(type) {
	case nil:
		base = http.DefaultTransport.(*http.Transport)
	case *http.Transport:
		base = transport
	default:
		return &client
	}

	pinned := base.Clone()
	dial := base.DialContext
	if dial == nil {
		dial = (&net.Dialer{Timeout: 2 * time.Second}).DialContext
	}
	pinned.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return dial(ctx, network, address)
		}
		d.mu.Lock()
		addresses := d.resolved[normalizedHost(host)]
		d.mu.Unlock()
		if len(addresses) == 0 {
			return dial(ctx, network, address)
		}

		var lastErr error
		for _, ip := range addresses {
			conn, err := dial(ctx, network, net.JoinHostPort(ip, port))
			if err == nil {
				return conn, nil
			}
			lastErr = err
		}

		return nil, lastErr
	}
	client.Transport = pinned

	return &client
}

func (d *discovery) requireFetchable(ctx context.Context, target, resourceURL string) error {
	if err := requireSecure(target); err != nil {
		return err
	}

	return d.requireNotInternal(ctx, target, resourceURL, true)
}

func requireSecure(target string) error {
	parsed, err := parseURL(target)
	if err != nil {
		return err
	}
	if parsed.Scheme == "https" || (parsed.Scheme == "http" && isLocalhost(normalizedHost(parsed.Hostname()))) {
		return nil
	}

	return oauthErrorf("OAuth endpoint [%s] must be served over HTTPS.", target)
}

// requireNotInternal refuses an endpoint on a loopback, private, or reserved
// address, unless the resource itself is on one, as a resource on a private
// network may use an authorization server there too.
func (d *discovery) requireNotInternal(ctx context.Context, target, resourceURL string, resolve bool) error {
	parsed, err := parseURL(target)
	if err != nil {
		return err
	}
	host := normalizedHost(parsed.Hostname())
	refused := oauthErrorf("OAuth endpoint [%s] cannot use a private, internal, or unresolvable host.", target)

	if !isLocalhost(host) && !isIPAddress(host) {
		if !resolve || (usesProxy() && !isLocalName(host)) {
			return nil
		}
		if len(d.resolve(ctx, host)) == 0 {
			return refused
		}
	}

	resource, err := parseURL(resourceURL)
	if err != nil {
		return err
	}
	if !d.isInternalHost(ctx, host) || d.isPrivateHost(ctx, normalizedHost(resource.Hostname())) {
		return nil
	}

	return refused
}

func (d *discovery) isInternalHost(ctx context.Context, host string) bool {
	if isLocalhost(host) {
		return true
	}
	for _, address := range d.addresses(ctx, host) {
		if !isPublicAddress(address) {
			return true
		}
	}

	return false
}

func (d *discovery) isPrivateHost(ctx context.Context, host string) bool {
	if isLocalhost(host) {
		return true
	}
	addresses := d.addresses(ctx, host)
	if len(addresses) == 0 {
		return false
	}
	for _, address := range addresses {
		if isPublicAddress(address) {
			return false
		}
	}

	return true
}

func (d *discovery) addresses(ctx context.Context, host string) []string {
	if isIPAddress(host) {
		return []string{host}
	}

	return d.resolve(ctx, host)
}

// resolve looks host up once, remembering its addresses for pinning.
func (d *discovery) resolve(ctx context.Context, host string) []string {
	d.mu.Lock()
	addresses, ok := d.resolved[host]
	d.mu.Unlock()
	if ok {
		return addresses
	}

	resolver := d.resolver
	if resolver == nil {
		resolver = net.DefaultResolver.LookupHost
	}
	found, err := resolver(ctx, host)
	if err != nil {
		found = nil
	}
	var valid []string
	for _, address := range found {
		if isIPAddress(normalizedHost(address)) {
			valid = append(valid, normalizedHost(address))
		}
	}

	d.mu.Lock()
	d.resolved[host] = valid
	d.mu.Unlock()

	return valid
}

func isLocalName(host string) bool {
	name := "." + strings.TrimRight(host, ".")
	for _, suffix := range []string{".localhost", ".local", ".internal", ".test"} {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}

	return false
}

func usesProxy() bool {
	for _, variable := range []string{"HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy"} {
		if os.Getenv(variable) != "" {
			return true
		}
	}

	return false
}

func isLocalhost(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

func isIPAddress(host string) bool {
	_, err := netip.ParseAddr(host)

	return err == nil
}

var nonPublicPrefixes = func() []netip.Prefix {
	var prefixes []netip.Prefix
	for _, prefix := range []string{
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16",
		"172.16.0.0/12", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "192.168.0.0/16",
		"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4",
		"::/96", "::1/128", "64:ff9b:1::/48", "100::/64", "2001::/23", "2001:db8::/32",
		"2002::/16", "fc00::/7", "fe80::/10", "fec0::/10", "ff00::/8",
	} {
		prefixes = append(prefixes, netip.MustParsePrefix(prefix))
	}

	return prefixes
}()

var nat64 = netip.MustParsePrefix("64:ff9b::/96")

// isPublicAddress reports whether address is a globally routable unicast
// address, looking inside IPv4-mapped and NAT64 IPv6 addresses.
func isPublicAddress(address string) bool {
	ip, err := netip.ParseAddr(normalizedHost(address))
	if err != nil {
		return false
	}
	ip = ip.WithZone("")
	if ip.Is4In6() {
		return isPublicAddress(ip.Unmap().String())
	}
	if ip.Is6() && nat64.Contains(ip) {
		bytes := ip.As16()
		return isPublicAddress(netip.AddrFrom4([4]byte(bytes[12:])).String())
	}
	for _, prefix := range nonPublicPrefixes {
		if prefix.Contains(ip) {
			return false
		}
	}

	return true
}

func normalizedHost(host string) string {
	return strings.ToLower(strings.Trim(host, "[]"))
}

func parseURL(target string) (*url.URL, error) {
	parsed, err := url.Parse(target)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return nil, oauthErrorf("Unable to parse URL [%s] during OAuth discovery.", target)
	}

	return parsed, nil
}

func origin(target string) (string, error) {
	parsed, err := parseURL(target)
	if err != nil {
		return "", err
	}

	return parsed.Scheme + "://" + parsed.Host, nil
}

// wellKnown is the well-known location of a URL's metadata of a type, with
// the URL's path appended (RFC 9728).
func wellKnown(target, kind string) (string, error) {
	parsed, err := parseURL(target)
	if err != nil {
		return "", err
	}

	return parsed.Scheme + "://" + parsed.Host + "/.well-known/" + kind + parsed.EscapedPath(), nil
}

// equal compares secrets and identifiers in constant time.
func equal(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}
