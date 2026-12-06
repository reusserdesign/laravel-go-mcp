package client

import (
	"encoding/base64"
	"slices"
	"strings"
)

// Implementation is the name and version of an MCP client or server, with
// what it says about itself.
type Implementation struct {
	Name        string
	Version     string
	Title       string
	Description string
	WebsiteURL  string
	Icons       []Icon
}

// Icon is an image a client may show for a server.
type Icon struct {
	Src      string
	MimeType string
	Sizes    []string
	// Theme is light or dark, when the icon suits only one.
	Theme string
}

func (i Implementation) message() map[string]any {
	info := map[string]any{"name": i.Name, "version": i.Version}
	if i.Title != "" {
		info["title"] = i.Title
	}
	if i.Description != "" {
		info["description"] = i.Description
	}
	if i.WebsiteURL != "" {
		info["websiteUrl"] = i.WebsiteURL
	}
	if len(i.Icons) > 0 {
		icons := make([]any, len(i.Icons))
		for n, icon := range i.Icons {
			entry := map[string]any{"src": icon.Src}
			if icon.MimeType != "" {
				entry["mimeType"] = icon.MimeType
			}
			if len(icon.Sizes) > 0 {
				entry["sizes"] = icon.Sizes
			}
			if icon.Theme != "" {
				entry["theme"] = icon.Theme
			}
			icons[n] = entry
		}
		info["icons"] = icons
	}

	return info
}

// implementationFrom reads serverInfo, or returns nil when it's malformed.
func implementationFrom(value any) *Implementation {
	data, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	name, nameOK := data["name"].(string)
	version, versionOK := data["version"].(string)
	if !nameOK || !versionOK {
		return nil
	}
	title, ok1 := optionalString(data, "title")
	description, ok2 := optionalString(data, "description")
	website, ok3 := optionalString(data, "websiteUrl")
	if !ok1 || !ok2 || !ok3 {
		return nil
	}

	info := &Implementation{Name: name, Version: version, Title: title, Description: description, WebsiteURL: website}
	if raw, present := data["icons"]; present {
		list, ok := raw.([]any)
		if !ok {
			return nil
		}
		for _, entry := range list {
			icon, ok := entry.(map[string]any)
			if !ok {
				return nil
			}
			src, ok := icon["src"].(string)
			if !ok {
				return nil
			}
			mimeType, _ := icon["mimeType"].(string)
			theme, _ := icon["theme"].(string)
			if theme != "light" && theme != "dark" {
				theme = ""
			}
			info.Icons = append(info.Icons, Icon{Src: src, MimeType: mimeType, Sizes: stringList(icon["sizes"]), Theme: theme})
		}
	}

	return info
}

// InitializeResult is how a legacy server answered initialize.
type InitializeResult struct {
	ProtocolVersion string
	Capabilities    map[string]any
	ServerInfo      Implementation
	Instructions    string
}

func initializeResultFrom(payload map[string]any) (*InitializeResult, error) {
	version, _ := payload["protocolVersion"].(string)
	accepted := []string{}
	for _, candidate := range []string{"2025-11-25", "2025-06-18", "2025-03-26"} {
		if supported(candidate) {
			accepted = append(accepted, candidate)
		}
	}
	if !slices.Contains(accepted, version) {
		shown := version
		if shown == "" {
			shown = "none"
		}

		return nil, clientErrorf("The server chose protocol version [%s]. This client supports [%s].", shown, strings.Join(accepted, ", "))
	}

	capabilities, ok := payload["capabilities"].(map[string]any)
	info := implementationFrom(payload["serverInfo"])
	if !ok || info == nil {
		return nil, clientErrorf("Invalid initialize response from server.")
	}
	instructions, _ := payload["instructions"].(string)

	return &InitializeResult{ProtocolVersion: version, Capabilities: capabilities, ServerInfo: *info, Instructions: instructions}, nil
}

// DiscoverResult is how a stateless server answered server/discover.
type DiscoverResult struct {
	SupportedVersions []string
	Capabilities      map[string]any
	// ServerInfo is nil when the server didn't say who it is.
	ServerInfo   *Implementation
	Instructions string
}

func discoverResultFrom(payload map[string]any) (*DiscoverResult, error) {
	versions, ok := payload["supportedVersions"].([]any)
	capabilities, isObject := payload["capabilities"].(map[string]any)
	if !ok || !isObject {
		return nil, clientErrorf("Invalid discover response from server.")
	}
	meta, _ := payload["_meta"].(map[string]any)
	instructions, _ := payload["instructions"].(string)

	return &DiscoverResult{
		SupportedVersions: stringList(versions),
		Capabilities:      capabilities,
		ServerInfo:        implementationFrom(meta[metaServerInfo]),
		Instructions:      instructions,
	}, nil
}

// ToolResult is the result of calling a tool.
type ToolResult struct {
	// Content are the content blocks, such as {"type": "text", "text": "…"}.
	Content []map[string]any
	// IsError says the tool failed; Content says how.
	IsError bool
	// StructuredContent is the tool's structured output, if any.
	StructuredContent map[string]any
	// Meta is the result's _meta.
	Meta map[string]any
}

func toolResultFrom(result map[string]any) (*ToolResult, error) {
	content, ok := listOr(result, "content")
	isError, isBool := boolOr(result, "isError")
	if !ok || !isBool {
		return nil, clientErrorf("Invalid tools/call result from server.")
	}
	structured, _ := result["structuredContent"].(map[string]any)
	meta, _ := result["_meta"].(map[string]any)

	return &ToolResult{Content: objects(content), IsError: isError, StructuredContent: structured, Meta: meta}, nil
}

// Text is the text of the result's text content blocks, joined.
func (r *ToolResult) Text() string { return textOf(r.Content) }

// String is the result's text.
func (r *ToolResult) String() string { return r.Text() }

// PromptResult is a prompt's messages.
type PromptResult struct {
	// Messages are the messages, each with a role and content.
	Messages    []map[string]any
	Description string
	// Meta is the result's _meta.
	Meta map[string]any
}

func promptResultFrom(result map[string]any) (*PromptResult, error) {
	messages, ok := listOr(result, "messages")
	description, isString := optionalString(result, "description")
	if !ok || !isString {
		return nil, clientErrorf("Invalid prompts/get result from server.")
	}
	meta, _ := result["_meta"].(map[string]any)

	return &PromptResult{Messages: objects(messages), Description: description, Meta: meta}, nil
}

// Text is the text of the messages' text content, joined.
func (r *PromptResult) Text() string {
	var text strings.Builder
	for _, message := range r.Messages {
		content, ok := message["content"].(map[string]any)
		if !ok {
			continue
		}
		if value, ok := content["text"].(string); ok && content["type"] == "text" {
			text.WriteString(value)
		}
	}

	return text.String()
}

// String is the messages' text.
func (r *PromptResult) String() string { return r.Text() }

// ResourceReadResult is a resource's contents.
type ResourceReadResult struct {
	// Contents are the contents, each with a uri and text or a base64 blob.
	Contents []map[string]any
	// Meta is the result's _meta.
	Meta map[string]any
}

func resourceReadResultFrom(result map[string]any) (*ResourceReadResult, error) {
	contents, ok := listOr(result, "contents")
	if !ok {
		return nil, clientErrorf("Invalid resources/read result from server.")
	}
	meta, _ := result["_meta"].(map[string]any)

	return &ResourceReadResult{Contents: objects(contents), Meta: meta}, nil
}

// MimeType is the MIME type of the first contents that have one.
func (r *ResourceReadResult) MimeType() string {
	for _, content := range r.Contents {
		if mimeType, ok := content["mimeType"].(string); ok && mimeType != "" {
			return mimeType
		}
	}

	return ""
}

// Content is the contents joined: text as it is, and blobs decoded.
func (r *ResourceReadResult) Content() string { return string(r.Bytes()) }

// Bytes is the contents joined: text as it is, and blobs decoded.
func (r *ResourceReadResult) Bytes() []byte {
	var joined []byte
	for _, content := range r.Contents {
		if text, ok := content["text"].(string); ok {
			joined = append(joined, text...)
			continue
		}
		if blob, ok := content["blob"].(string); ok {
			if decoded, err := base64.StdEncoding.DecodeString(blob); err == nil {
				joined = append(joined, decoded...)
			}
		}
	}

	return joined
}

// String is the contents.
func (r *ResourceReadResult) String() string { return r.Content() }

func textOf(blocks []map[string]any) string {
	var text strings.Builder
	for _, block := range blocks {
		if value, ok := block["text"].(string); ok && block["type"] == "text" {
			text.WriteString(value)
		}
	}

	return text.String()
}

// optionalString is the string at key, reporting false when it's present but
// not a string.
func optionalString(data map[string]any, key string) (string, bool) {
	value, present := data[key]
	if !present || value == nil {
		return "", true
	}
	text, ok := value.(string)

	return text, ok
}

// optionalObject is the object at key, reporting false when it's present but
// not an object.
func optionalObject(data map[string]any, key string) (map[string]any, bool) {
	value, present := data[key]
	if !present || value == nil {
		return nil, true
	}
	object, ok := value.(map[string]any)

	return object, ok
}

// listOr is the list at key, empty when it's missing, reporting false when
// it isn't a list.
func listOr(data map[string]any, key string) ([]any, bool) {
	value, present := data[key]
	if !present || value == nil {
		return nil, true
	}
	list, ok := value.([]any)

	return list, ok
}

func boolOr(data map[string]any, key string) (bool, bool) {
	value, present := data[key]
	if !present || value == nil {
		return false, true
	}
	flag, ok := value.(bool)

	return flag, ok
}

// objects are the objects of a list, skipping anything else.
func objects(list []any) []map[string]any {
	all := []map[string]any{}
	for _, item := range list {
		if object, ok := item.(map[string]any); ok {
			all = append(all, object)
		}
	}

	return all
}

// stringList are the strings of a list, skipping anything else.
func stringList(value any) []string {
	list, _ := value.([]any)
	all := []string{}
	for _, item := range list {
		if text, ok := item.(string); ok {
			all = append(all, text)
		}
	}

	return all
}
