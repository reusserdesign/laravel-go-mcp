package mcp

import (
	"context"
	"strings"
)

// Resource is data a client can read by URI, such as a document, a record,
// or a file:
//
//	type WeatherGuidelinesResource struct{}
//
//	func (WeatherGuidelinesResource) Description() string { return "Guidelines for using the weather tools." }
//	func (WeatherGuidelinesResource) URI() string         { return "weather://resources/guidelines" }
//	func (WeatherGuidelinesResource) MimeType() string    { return "text/markdown" }
//
//	func (WeatherGuidelinesResource) Handle(r *mcp.Request) (*mcp.Response, error) {
//		return mcp.Text("# Weather guidelines\n..."), nil
//	}
//
// A resource with a URITemplate method answers every URI the template
// matches, and the template's variables are the request's arguments:
//
//	func (UserFileResource) URITemplate() string { return "file://users/{user}/files/{file}" }
//
//	func (UserFileResource) Handle(r *mcp.Request) (*mcp.Response, error) {
//		return mcp.Text("File " + r.String("file") + " of user " + r.String("user")), nil
//	}
//
// A resource may also define any of these methods:
//
//	Name() string                // Defaults to the kebab-cased type name without a Resource suffix.
//	Title() string               // Defaults to the type name's words.
//	URI() string                 // Defaults to file://resources/{name}, or ui://resources/{name} for an app.
//	URITemplate() string         // Makes the resource a resource template.
//	MimeType() string            // Defaults to text/plain, or text/html;profile=mcp-app for an app.
//	App() mcp.AppMeta            // Makes the resource an MCP App. See [AppMeta].
//	Annotations() mcp.Annotations
//	Size() int64                 // The size of the contents in bytes, if known.
//	Icons() []mcp.Icon
//	Meta() map[string]any
//	Cache() mcp.Cacheable        // How long clients may cache the contents, over the server's default.
//	ShouldRegister(r *mcp.Request) bool
//	Complete(argument, value string, context map[string]string) []string // Suggestions for a template variable.
//
// An error from Handle, or an [Error] response, becomes a JSON-RPC error.
type Resource interface {
	Description() string
	Handle(r *Request) (*Response, error)
}

func resourceName(resource Resource) string {
	if named, ok := resource.(interface{ Name() string }); ok {
		return named.Name()
	}

	return kebabName(typeName(resource), "Resource")
}

func resourceTitle(resource Resource) string {
	if titled, ok := resource.(interface{ Title() string }); ok {
		return titled.Title()
	}

	return headline(typeName(resource))
}

func resourceURI(resource Resource) string {
	if located, ok := resource.(interface{ URI() string }); ok {
		return located.URI()
	}

	if _, isApp := appMeta(resource); isApp {
		return "ui://resources/" + resourceName(resource)
	}

	return "file://resources/" + resourceName(resource)
}

// ResourceURI is the URI resource is read at, or its URI template as
// written for a resource template.
func ResourceURI(resource Resource) string {
	if template, templated := resourceTemplate(resource); templated {
		return template.String()
	}

	return resourceURI(resource)
}

// resourceTemplate is the resource's URI template, if it's a resource
// template. Server.Check has already parsed it.
func resourceTemplate(resource Resource) (URITemplate, bool) {
	templated, ok := resource.(interface{ URITemplate() string })
	if !ok {
		return URITemplate{}, false
	}
	template, err := ParseURITemplate(templated.URITemplate())

	return template, err == nil
}

func resourceMimeType(resource Resource) string {
	if typed, ok := resource.(interface{ MimeType() string }); ok {
		return typed.MimeType()
	}

	if _, isApp := appMeta(resource); isApp {
		return AppMimeType
	}

	return "text/plain"
}

func resourceCache(resource Resource) (Cacheable, bool) {
	if cached, ok := resource.(interface{ Cache() Cacheable }); ok {
		return cached.Cache(), true
	}

	return Cacheable{}, false
}

func resourceDefinition(ctx context.Context, resource Resource) message {
	definition := message{
		"name":        resourceName(resource),
		"title":       resourceTitle(resource),
		"description": resource.Description(),
		"mimeType":    resourceMimeType(resource),
	}

	template, templated := resourceTemplate(resource)
	if templated {
		definition["uriTemplate"] = template.String()
	} else {
		definition["uri"] = resourceURI(resource)
	}
	if annotated, ok := resource.(interface{ Annotations() Annotations }); ok && !annotated.Annotations().empty() {
		definition["annotations"] = annotated.Annotations().message()
	}
	if sized, ok := resource.(interface{ Size() int64 }); ok && !templated {
		definition["size"] = sized.Size()
	}
	addPresentation(ctx, definition, resource)
	if app, ok := appMeta(resource); ok {
		meta, _ := definition["_meta"].(map[string]any)
		definition["_meta"] = withEntry(meta, "ui", app.message(ctx))
	}

	return definition
}

// completer is a prompt or resource that suggests argument values.
type completer interface {
	Complete(argument, value string, context map[string]string) []string
}

// complete is the suggestions a prompt or resource gives for an argument as
// the user types it.
func complete(primitive any, argument, value string, context map[string]string) []string {
	if completing, ok := primitive.(completer); ok {
		return completing.Complete(argument, value, context)
	}

	return nil
}

// CompleteFrom is the candidates that start with value, ignoring case, in
// their order: the suggestions a Complete method gives from a fixed list.
//
//	func (CityResource) Complete(argument, value string, _ map[string]string) []string {
//		return mcp.CompleteFrom(value, "Paris", "Prague", "Tokyo")
//	}
func CompleteFrom(value string, candidates ...string) []string {
	prefix := strings.ToLower(value)
	matches := []string{}
	for _, candidate := range candidates {
		if strings.HasPrefix(strings.ToLower(candidate), prefix) {
			matches = append(matches, candidate)
		}
	}

	return matches
}
