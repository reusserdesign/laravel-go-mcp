package mcp

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"go.laravel.com/config"
	"go.laravel.com/storage"
)

// LinkTo is a link to resource, from a tool or a prompt, with the
// resource's URI, name, title, description, MIME type, annotations, and
// icons. A resource template has no single URI, so link to one of its URIs
// with [Link] instead.
func LinkTo(ctx context.Context, resource Resource) (*Response, error) {
	if _, templated := resourceTemplate(resource); templated {
		return nil, errors.New("mcp: resource links require a concrete URI; link to a resource template's URI with mcp.Link")
	}

	link := ResourceLink{
		URI:         resourceURI(resource),
		Name:        resourceName(resource),
		Title:       resourceTitle(resource),
		Description: resource.Description(),
		MimeType:    resourceMimeType(resource),
	}
	if annotated, ok := resource.(interface{ Annotations() Annotations }); ok {
		link.Annotations = annotated.Annotations()
	}
	if sized, ok := resource.(interface{ Size() int64 }); ok {
		link.Size = sized.Size()
	}
	if iconed, ok := resource.(interface{ Icons() []Icon }); ok {
		for _, icon := range iconed.Icons() {
			if !strings.Contains(icon.Src, "://") && !strings.HasPrefix(icon.Src, "data:") {
				icon.Src = appURL(ctx, icon.Src)
			}
			link.Icons = append(link.Icons, icon)
		}
	}

	return Link(link), nil
}

// Embed reads resource and embeds its contents in a tool's result or a
// prompt's messages, so the client gets them without another request. For a
// resource template, arguments fill in every variable, percent-encoded;
// other resources take none. The resource must answer with exactly one piece of content. When it
// answers with an [Error], so does Embed.
//
//	return mcp.Embed(r, CityResource{}, map[string]string{"city": "Paris"})
func Embed(r *Request, resource Resource, arguments map[string]string) (*Response, error) {
	uri := resourceURI(resource)
	template, templated := resourceTemplate(resource)
	switch {
	case templated:
		encoded := map[string]string{}
		for _, name := range template.Variables() {
			if arguments[name] == "" {
				return nil, fmt.Errorf("mcp: missing a value for the [%s] variable of URI template [%s]", name, template)
			}
			encoded[name] = rawURLEncode(arguments[name])
		}
		uri = template.Expand(encoded)
	case len(arguments) > 0:
		return nil, errors.New("mcp: only resource templates accept arguments when embedded")
	}

	variables := map[string]any{}
	for name, value := range arguments {
		variables[name] = value
	}
	inner := NewRequest(r.Context, variables)
	inner.meta, inner.http, inner.server, inner.uri = maps.Clone(r.meta), r.http, r.server, uri
	app, isApp := appMeta(resource)
	inner.app = app

	res, err := run(resource.Handle, inner)
	if err != nil {
		return nil, err
	}
	if res.isError {
		return Error(res.Text()), nil
	}
	if len(res.content) != 1 {
		return nil, fmt.Errorf("mcp: resource [%s] must return exactly one content item to be embedded, but returned %d", uri, len(res.content))
	}
	if kind := res.content[0].kind; kind == linkContent || kind == embeddedContent {
		return nil, fmt.Errorf("mcp: resource [%s] answered with content that can't be embedded", uri)
	}

	contents := res.content[0].resourceContents(uri, resourceMimeType(resource))
	if isApp {
		meta, _ := contents["_meta"].(map[string]any)
		contents["_meta"] = withEntry(meta, "ui", app.message(r))
	}
	content := Content{kind: embeddedContent, embedded: contents}
	if annotated, ok := resource.(interface{ Annotations() Annotations }); ok {
		content.annotations = annotated.Annotations()
	}

	return Many(content), nil
}

// AsResource embeds the response's text and binary content as the contents
// of a resource at uri, which the client may not be able to read on its
// own, such as a generated report:
//
//	return mcp.Text(csv).AsResource("reports://daily.csv", "text/csv"), nil
//
// An empty mimeType leaves it out. Other content is left as it is.
func (r *Response) AsResource(uri, mimeType string) *Response {
	for i, content := range r.content {
		var contents message
		switch content.kind {
		case textContent:
			contents = message{"uri": uri, "text": content.text}
		case blobContent:
			contents = message{"uri": uri, "blob": base64.StdEncoding.EncodeToString(content.data)}
		default:
			continue
		}
		if mime := orDefault(mimeType, content.mimeType); mime != "" {
			contents["mimeType"] = mime
		}
		if len(content.meta) > 0 {
			contents["_meta"] = content.meta
		}
		r.content[i] = Content{kind: embeddedContent, embedded: contents, role: content.role, annotations: content.annotations}
	}

	return r
}

// WithAnnotations sets the annotations of every piece of content.
func (r *Response) WithAnnotations(annotations Annotations) *Response {
	for i := range r.content {
		r.content[i] = r.content[i].WithAnnotations(annotations)
	}

	return r
}

// MergeAnnotations sets the annotations given on every piece of content and
// keeps their others, as laravel/mcp's annotations argument does for an
// embedded resource, which keeps the resource's own:
//
//	res, err := mcp.Embed(r, ReportResource{}, nil)
//	if err != nil {
//		return nil, err
//	}
//	return res.MergeAnnotations(mcp.Annotations{Priority: new(0.2)}), nil
func (r *Response) MergeAnnotations(annotations Annotations) *Response {
	for i := range r.content {
		r.content[i] = r.content[i].MergeAnnotations(annotations)
	}

	return r
}

// FromStorage is the image or audio file at path on a storage disk: the
// default disk when disk is "". Its MIME type comes from the disk.
func FromStorage(ctx context.Context, path, disk string) (*Response, error) {
	get, mimeType := storage.Get, storage.MimeType
	if disk != "" {
		get, mimeType = storage.Use(disk).Get, storage.Use(disk).MimeType
	}

	data, err := get(ctx, path)
	if err != nil {
		return nil, fmt.Errorf("mcp: file not found at path [%s]: %w", path, err)
	}
	kind, err := mimeType(ctx, path)
	if err != nil || kind == "" {
		return nil, fmt.Errorf("mcp: unable to determine the MIME type of [%s]", path)
	}
	kind, _, _ = strings.Cut(kind, ";")

	switch {
	case strings.HasPrefix(kind, "image/"):
		return Image(data, kind), nil
	case strings.HasPrefix(kind, "audio/"):
		return Audio(data, kind), nil
	}

	return nil, fmt.Errorf("mcp: unsupported MIME type [%s] for [%s]", kind, path)
}

// HTML is the text of an HTML file, such as an app resource's page: path is
// absolute, or relative to the application's resources directory.
func HTML(ctx context.Context, path string) (*Response, error) {
	if !filepath.IsAbs(path) {
		path = filepath.Join(config.From(ctx).App.BasePath, "resources", path)
	}
	page, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("mcp: file not found at path [%s]: %w", path, err)
	}

	return Text(string(page)), nil
}
