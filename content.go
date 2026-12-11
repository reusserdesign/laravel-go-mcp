package mcp

import (
	"context"
	"encoding/base64"
	"fmt"
	"maps"
	"strings"
	"time"

	"go.laravel.com/config"
)

// Role says who a prompt message or piece of content is meant for.
type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// Annotations are hints for the client about a resource or a piece of
// content.
type Annotations struct {
	Audience []Role
	// Priority goes from 0, entirely optional, to 1, effectively required.
	Priority *float64
	// LastModified is an ISO 8601 timestamp, such as 2025-01-12T15:00:58Z.
	LastModified string
}

// merge is a with each annotation over sets replacing a's.
func (a Annotations) merge(over Annotations) Annotations {
	if over.Audience != nil {
		a.Audience = over.Audience
	}
	if over.Priority != nil {
		a.Priority = over.Priority
	}
	if over.LastModified != "" {
		a.LastModified = over.LastModified
	}

	return a
}

// check reports a priority outside 0 to 1, or a LastModified that isn't an
// ISO 8601 timestamp.
func (a Annotations) check() error {
	if a.Priority != nil && (*a.Priority < 0 || *a.Priority > 1) {
		return fmt.Errorf("priority must be between 0.0 and 1.0, got %v", *a.Priority)
	}
	if a.LastModified != "" {
		if _, err := time.Parse(time.RFC3339, a.LastModified); err != nil {
			if _, err := time.Parse(time.DateOnly, a.LastModified); err != nil {
				return fmt.Errorf("LastModified must be a valid ISO 8601 timestamp, got %q", a.LastModified)
			}
		}
	}
	for _, role := range a.Audience {
		if role != RoleUser && role != RoleAssistant {
			return fmt.Errorf("the audience must be user or assistant, got %q", role)
		}
	}

	return nil
}

func (a Annotations) empty() bool {
	return len(a.Audience) == 0 && a.Priority == nil && a.LastModified == ""
}

func (a Annotations) message() message {
	annotations := message{}
	if len(a.Audience) > 0 {
		annotations["audience"] = a.Audience
	}
	if a.Priority != nil {
		annotations["priority"] = min(max(*a.Priority, 0), 1)
	}
	if a.LastModified != "" {
		annotations["lastModified"] = a.LastModified
	}

	return annotations
}

// IconTheme is the background an icon is drawn for.
type IconTheme string

const (
	IconLight IconTheme = "light"
	IconDark  IconTheme = "dark"
)

// Icon is an icon a client may show for a server, tool, resource, or prompt.
//
// A Src such as mcp/icon.png becomes a URL under the application's APP_URL.
// Put a square PNG first: clients must support PNG and JPEG, and only some
// render SVG.
type Icon struct {
	Src      string
	MimeType string
	// Sizes are such as 48x48, or any for a scalable icon.
	Sizes []string
	Theme IconTheme
}

func (i Icon) message(ctx context.Context) message {
	src := i.Src
	if !strings.Contains(src, "://") && !strings.HasPrefix(src, "data:") {
		src = appURL(ctx, src)
	}

	icon := message{"src": src}
	if i.MimeType != "" {
		icon["mimeType"] = i.MimeType
	}
	if len(i.Sizes) > 0 {
		icon["sizes"] = i.Sizes
	}
	if i.Theme != "" {
		icon["theme"] = i.Theme
	}

	return icon
}

func icons(ctx context.Context, list []Icon) []message {
	resolved := make([]message, len(list))
	for i, icon := range list {
		resolved[i] = icon.message(ctx)
	}

	return resolved
}

// appURL is path under the application's APP_URL.
func appURL(ctx context.Context, path string) string {
	base := strings.TrimRight(config.From(ctx).App.URL, "/")

	return base + "/" + strings.TrimLeft(path, "/")
}

// ResourceLink links to a resource from a tool or a prompt.
type ResourceLink struct {
	URI         string
	Name        string
	Title       string
	Description string
	MimeType    string
	// Size is the size of the resource in bytes, when known.
	Size        int64
	Annotations Annotations
	Icons       []Icon
}

func (l ResourceLink) block(ctx context.Context) message {
	block := message{"type": "resource_link", "uri": l.URI, "name": l.Name}
	if l.Title != "" {
		block["title"] = l.Title
	}
	if l.Description != "" {
		block["description"] = l.Description
	}
	if l.MimeType != "" {
		block["mimeType"] = l.MimeType
	}
	if l.Size > 0 {
		block["size"] = l.Size
	}
	if !l.Annotations.empty() {
		block["annotations"] = l.Annotations.message()
	}
	if len(l.Icons) > 0 {
		block["icons"] = icons(ctx, l.Icons)
	}

	return block
}

type contentKind int

const (
	textContent contentKind = iota
	imageContent
	audioContent
	blobContent
	linkContent
	embeddedContent
)

// Content is one piece of a response: text, an image, audio, binary data, or
// a resource link. Most handlers build responses with [Text] and the other
// constructors; use Content to set a role, annotations, or _meta on one piece
// of a response with several.
type Content struct {
	kind        contentKind
	text        string
	data        []byte
	mimeType    string
	link        ResourceLink
	embedded    message
	role        Role
	annotations Annotations
	meta        map[string]any
	// mirrorsStructured marks text that repeats the structured content.
	mirrorsStructured bool
}

// TextContent is text.
func TextContent(text string) Content {
	return Content{kind: textContent, text: text}
}

// ImageContent is image bytes, sent base64-encoded.
func ImageContent(data []byte, mimeType string) Content {
	return Content{kind: imageContent, data: data, mimeType: mimeType}
}

// AudioContent is audio bytes, sent base64-encoded.
func AudioContent(data []byte, mimeType string) Content {
	return Content{kind: audioContent, data: data, mimeType: mimeType}
}

// BlobContent is binary contents of a resource. The resource's MIME type
// applies unless WithMimeType gives another.
func BlobContent(data []byte) Content {
	return Content{kind: blobContent, data: data}
}

// LinkContent is a link to a resource the client may read.
func LinkContent(link ResourceLink) Content {
	return Content{kind: linkContent, link: link}
}

// AsAssistant marks a prompt message as the assistant's. Messages are the
// user's otherwise.
func (c Content) AsAssistant() Content {
	c.role = RoleAssistant

	return c
}

// WithMimeType sets the MIME type of binary contents.
func (c Content) WithMimeType(mimeType string) Content {
	c.mimeType = mimeType

	return c
}

// WithAnnotations sets the content's annotations: its audience, priority,
// and when it last changed.
func (c Content) WithAnnotations(annotations Annotations) Content {
	c.annotations = annotations

	return c
}

// MergeAnnotations sets the annotations given and keeps the content's
// others, such as an embedded resource's own:
//
//	content.MergeAnnotations(mcp.Annotations{Priority: new(0.2)})
func (c Content) MergeAnnotations(annotations Annotations) Content {
	c.annotations = c.annotations.merge(annotations)

	return c
}

// WithMeta sets a _meta entry on this piece of content.
func (c Content) WithMeta(key string, value any) Content {
	c.meta = withEntry(c.meta, key, value)

	return c
}

// Text is the text of text content, or "".
func (c Content) Text() string {
	if c.kind != textContent {
		return ""
	}

	return c.text
}

// Role is who the content is meant for: the user unless it's marked as the
// assistant's.
func (c Content) Role() Role {
	if c.role == "" {
		return RoleUser
	}

	return c.role
}

// block is the content block a tool result or prompt message carries.
func (c Content) block(ctx context.Context) message {
	var block message
	switch c.kind {
	case textContent:
		block = message{"type": "text", "text": c.text}
	case imageContent:
		block = message{"type": "image", "data": base64.StdEncoding.EncodeToString(c.data), "mimeType": c.mimeType}
	case audioContent:
		block = message{"type": "audio", "data": base64.StdEncoding.EncodeToString(c.data), "mimeType": c.mimeType}
	case blobContent:
		block = message{"type": "resource", "resource": message{
			"uri":      "",
			"mimeType": orDefault(c.mimeType, "application/octet-stream"),
			"blob":     base64.StdEncoding.EncodeToString(c.data),
		}}
	case linkContent:
		block = c.link.block(ctx)
	case embeddedContent:
		block = message{"type": "resource", "resource": c.embedded}
	}

	if !c.annotations.empty() {
		block["annotations"] = c.annotations.message()
	}
	if len(c.meta) > 0 {
		block["_meta"] = c.meta
	}

	return block
}

// resourceContents is the contents of a resource read from uri.
func (c Content) resourceContents(uri, mimeType string) message {
	var contents message
	switch c.kind {
	case textContent:
		contents = message{"uri": uri, "mimeType": mimeType, "text": c.text}
	case imageContent, audioContent, blobContent:
		contents = message{"uri": uri, "mimeType": orDefault(c.mimeType, mimeType), "blob": base64.StdEncoding.EncodeToString(c.data)}
	case linkContent:
		contents = message{"uri": uri, "mimeType": mimeType, "text": c.link.URI}
	case embeddedContent:
		contents = maps.Clone(c.embedded)
		contents["uri"] = uri
	}

	if len(c.meta) > 0 {
		contents["_meta"] = c.meta
	}

	return contents
}

// withEntry is a copy of entries with key set, leaving entries unchanged.
func withEntry(entries map[string]any, key string, value any) map[string]any {
	copied := maps.Clone(entries)
	if copied == nil {
		copied = map[string]any{}
	}
	copied[key] = value

	return copied
}

func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}

	return value
}
