package client_test

import (
	"encoding/json/v2"
	"net/http"
	"net/url"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/laraveltest"
	"go.laravel.com/web"

	"github.com/reusserdesign/laravel-go-mcp/client"
)

// oauthApp is an application at appURL with the OAuth routes of the linear
// client, which reaches w.
func oauthApp(t *testing.T, w *oauthWorld, appURL string, route client.OAuthRoute) (*laraveltest.Client, *client.Manager) {
	t.Helper()

	manager := client.NewManager(map[string]client.Config{
		"linear": {
			URL:   w.resourceURL,
			OAuth: &client.OAuthConfig{},
			Options: []client.Option{
				client.WithHTTPClient(w.httpClient()),
				client.WithOAuthOptions(client.WithResolver(w.resolver())),
			},
		},
		"local": {Command: "true"},
	})
	route.Client = "linear"
	a := laraveltest.New(t, laravel.Options{Packages: []laravel.Package{
		client.NewOAuthRoutes(manager, route, client.OAuthRoute{Client: "local"}),
	}}, laraveltest.Env(map[string]string{"APP_URL": appURL, "APP_NAME": "Weather App", "APP_DEBUG": "false"}))

	return a, manager
}

func TestTheOAuthRoutesAuthorizeANamedClient(t *testing.T) {
	w := newOAuthWorld(t)
	w.metadata["client_id_metadata_document_supported"] = true
	var received *client.TokenSet
	a, _ := oauthApp(t, w, "https://app.example.com", client.OAuthRoute{
		Handler: func(r *web.Request, name string, token *client.TokenSet, returnTo string) *web.Response {
			received = token
			return web.Text("connected " + name)
		},
	})
	browser := a.WithoutRedirects()

	connect := browser.Get("/mcp/linear/connect").AssertFound()
	location := connect.Header.Get("Location")
	parsed, _ := url.Parse(location)
	query := parsed.Query()
	if parsed.Host != "auth.example.com" ||
		query.Get("redirect_uri") != "https://app.example.com/mcp/oauth/linear/callback" ||
		query.Get("client_id") != "https://app.example.com/mcp/oauth/linear/client-metadata.json" {
		t.Fatalf("unexpected authorization redirect %s", location)
	}
	if len(w.registrations) != 0 {
		t.Fatal("expected the client ID metadata document instead of registration")
	}

	callback := w.approve(location)
	browser.Get("/mcp/oauth/linear/callback?" + callback.Encode()).AssertOK().AssertSee("connected linear")
	if received == nil || received.AccessToken == "" || received.ClientID != "https://app.example.com/mcp/oauth/linear/client-metadata.json" {
		t.Fatalf("expected the handler to receive the token, got %+v", received)
	}

	browser.Get("/mcp/oauth/linear/callback?" + callback.Encode()).AssertInternalServerError()
}

func TestTheCallbackRedirectsHomeWithoutAHandler(t *testing.T) {
	w := newOAuthWorld(t)
	a, _ := oauthApp(t, w, "https://app.example.com", client.OAuthRoute{})
	browser := a.WithoutRedirects()

	location := browser.Get("/mcp/linear/connect").AssertFound().Header.Get("Location")
	browser.Get("/mcp/oauth/linear/callback?"+w.approve(location).Encode()).AssertFound().AssertHeader("Location", "/")
}

func TestTheCallbackRefusesAForgedState(t *testing.T) {
	w := newOAuthWorld(t)
	a, _ := oauthApp(t, w, "https://app.example.com", client.OAuthRoute{})
	browser := a.WithoutRedirects()

	location := browser.Get("/mcp/linear/connect").AssertFound().Header.Get("Location")
	callback := w.approve(location)
	callback.Set("state", "forged")

	browser.Get("/mcp/oauth/linear/callback?" + callback.Encode()).AssertInternalServerError()
	if len(w.requests()) != 0 {
		t.Fatal("expected no token request")
	}
}

func TestTheConnectRouteAcceptsAChallenge(t *testing.T) {
	w := newOAuthWorld(t)
	a, _ := oauthApp(t, w, "https://app.example.com", client.OAuthRoute{})
	metadata := "https://mcp.example.com/.well-known/oauth-protected-resource/mcp"

	location := a.WithoutRedirects().
		Get("/mcp/linear/connect?" + url.Values{"resource_metadata": {metadata}, "scope": {"mcp:admin"}}.Encode()).
		AssertFound().Header.Get("Location")
	parsed, _ := url.Parse(location)
	if scope := parsed.Query().Get("scope"); scope != "mcp:admin offline_access" {
		t.Fatalf("expected the challenge's scope, got %q", scope)
	}
}

func TestTheClientMetadataDocument(t *testing.T) {
	w := newOAuthWorld(t)
	a, _ := oauthApp(t, w, "https://app.example.com/", client.OAuthRoute{
		ClientMetadata: map[string]any{
			"logo_uri":      "https://app.example.com/logo.png",
			"redirect_uris": []string{"https://app.example.com/other"},
			"client_secret": "never-published",
		},
	})

	res := a.Get("/mcp/oauth/linear/client-metadata.json").AssertOK().AssertHeaderContains("Cache-Control", "public").AssertHeaderContains("Cache-Control", "max-age=3600")
	var document map[string]any
	if err := json.Unmarshal([]byte(res.Body), &document); err != nil {
		t.Fatal(err)
	}
	if document["client_id"] != "https://app.example.com/mcp/oauth/linear/client-metadata.json" ||
		document["client_name"] != "Weather App MCP Client" || document["client_uri"] != "https://app.example.com" ||
		document["token_endpoint_auth_method"] != "none" || document["logo_uri"] != "https://app.example.com/logo.png" {
		t.Fatalf("unexpected document %v", document)
	}
	redirects, _ := document["redirect_uris"].([]any)
	if len(redirects) != 2 || redirects[0] != "https://app.example.com/mcp/oauth/linear/callback" || redirects[1] != "https://app.example.com/other" {
		t.Fatalf("unexpected redirect URIs %v", redirects)
	}
	if _, leaked := document["client_secret"]; leaked {
		t.Fatal("the document must not publish a secret")
	}
}

func TestCustomRoutePaths(t *testing.T) {
	w := newOAuthWorld(t)
	a, _ := oauthApp(t, w, "https://app.example.com", client.OAuthRoute{
		ConnectPath:        "integrations/linear",
		CallbackPath:       "/integrations/linear/done",
		ClientMetadataPath: "/linear.json",
	})

	location := a.WithoutRedirects().Get("/integrations/linear").AssertFound().Header.Get("Location")
	parsed, _ := url.Parse(location)
	if got := parsed.Query().Get("redirect_uri"); got != "https://app.example.com/integrations/linear/done" {
		t.Fatalf("expected the custom callback, got %s", got)
	}
	a.Get("/linear.json").AssertOK().AssertJSONPath("client_id", "https://app.example.com/linear.json")
}

func TestTheConnectRouteRefusesAClientWithoutOAuth(t *testing.T) {
	w := newOAuthWorld(t)
	a, _ := oauthApp(t, w, "https://app.example.com", client.OAuthRoute{})

	res := a.WithoutRedirects().Get("/mcp/local/connect")
	if res.Status != http.StatusInternalServerError {
		t.Fatalf("expected an error for a local client, got %d", res.Status)
	}
}

func TestARouteNeedsAClientName(t *testing.T) {
	_, err := laravel.New(laravel.Options{Packages: []laravel.Package{client.NewOAuthRoutes(client.NewManager(nil), client.OAuthRoute{})}})
	if err == nil || !contains(err.Error(), "needs the name of its client") {
		t.Fatalf("expected a registration error, got %v", err)
	}
}

func TestAStepUpChallengeAddsToTheScopeAuthorizedBefore(t *testing.T) {
	w := newOAuthWorld(t)
	a, _ := oauthApp(t, w, "https://app.example.com", client.OAuthRoute{})
	browser := a.WithoutRedirects()

	location := browser.Get("/mcp/linear/connect").AssertFound().Header.Get("Location")
	browser.Get("/mcp/oauth/linear/callback?" + w.approve(location).Encode()).AssertFound()

	stepUp := browser.Get("/mcp/linear/connect?scope=mcp:admin").AssertFound().Header.Get("Location")
	parsed, _ := url.Parse(stepUp)
	if scope := parsed.Query().Get("scope"); scope != "mcp:read mcp:write offline_access mcp:admin" {
		t.Fatalf("expected the earlier scope kept, got %q", scope)
	}
}
