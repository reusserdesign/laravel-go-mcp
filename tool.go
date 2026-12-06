package mcp

import "context"

// Tool is an action a model can take by calling it with arguments:
//
//	// CurrentWeatherTool is advertised as current-weather, titled "Current Weather Tool".
//	type CurrentWeatherTool struct{}
//
//	type WeatherInput struct {
//		Location string `json:"location" description:"The location to get the weather for."`
//	}
//
//	func (CurrentWeatherTool) Description() string {
//		return "Fetches the current weather forecast for a specified location."
//	}
//
//	func (CurrentWeatherTool) Schema() mcp.Schema { return mcp.SchemaOf[WeatherInput]() }
//
//	func (CurrentWeatherTool) Annotations() mcp.ToolAnnotations {
//		return mcp.ToolAnnotations{ReadOnly: true}
//	}
//
//	func (CurrentWeatherTool) Handle(r *mcp.Request) (*mcp.Response, error) {
//		input, err := r.Validate[WeatherInput]()
//		if err != nil {
//			return nil, err
//		}
//
//		return mcp.Text("The weather in " + input.Location + " is sunny."), nil
//	}
//
// A tool may also define any of these methods, as a command defines Flags:
//
//	Name() string                    // Defaults to the kebab-cased type name without a Tool suffix.
//	Title() string                   // Defaults to the type name's words.
//	Schema() mcp.Schema              // The arguments' schema, which must be an object.
//	OutputSchema() mcp.Schema        // The schema of the tool's structured content.
//	Annotations() mcp.ToolAnnotations
//	Icons() []mcp.Icon
//	Meta() map[string]any            // _meta to advertise with the tool.
//	RendersApp() mcp.AppLink         // The app resource that shows the tool's results.
//	ShouldRegister(r *mcp.Request) bool // Whether to offer the tool to this caller.
//
// An error from Handle becomes a result with isError set, so the model sees
// what went wrong: validation errors list every message, 4xx errors such as
// web.Errorf(404, "…") show their message, and other errors show a generic
// message unless APP_DEBUG is on, and are reported.
type Tool interface {
	// Description says what the tool does and when to use it. Models choose
	// tools by their descriptions.
	Description() string
	Handle(r *Request) (*Response, error)
}

// ToolAnnotations are hints about how a tool behaves. Clients may use them
// to decide whether to ask before calling it; they're hints, not guarantees.
type ToolAnnotations struct {
	// ReadOnly says the tool doesn't change its environment.
	ReadOnly bool
	// Destructive says whether the tool may destroy or overwrite data. It
	// only means something for a tool that isn't read-only.
	Destructive *bool
	// Idempotent says calling the tool again with the same arguments has no
	// further effect.
	Idempotent bool
	// OpenWorld says whether the tool reaches outside the application, such
	// as to the web.
	OpenWorld *bool
}

func (a ToolAnnotations) message(title string) message {
	annotations := message{"title": title}
	if a.ReadOnly {
		annotations["readOnlyHint"] = true
	}
	if a.Destructive != nil {
		annotations["destructiveHint"] = *a.Destructive
	}
	if a.Idempotent {
		annotations["idempotentHint"] = true
	}
	if a.OpenWorld != nil {
		annotations["openWorldHint"] = *a.OpenWorld
	}

	return annotations
}

// ToolInfo is the tool a client is calling, as a server's AuthorizeTool hook
// sees it.
type ToolInfo struct {
	Name        string
	Title       string
	ReadOnly    bool
	Annotations ToolAnnotations
}

// ToolName is the name tool is called by.
func ToolName(tool Tool) string {
	if named, ok := tool.(interface{ Name() string }); ok {
		return named.Name()
	}

	return kebabName(typeName(tool), "Tool")
}

func toolTitle(tool Tool) string {
	if titled, ok := tool.(interface{ Title() string }); ok {
		return titled.Title()
	}

	return headline(typeName(tool))
}

func toolSchema(tool Tool) Schema {
	if schemed, ok := tool.(interface{ Schema() Schema }); ok {
		return schemed.Schema()
	}

	return nil
}

func toolAnnotations(tool Tool) ToolAnnotations {
	if annotated, ok := tool.(interface{ Annotations() ToolAnnotations }); ok {
		return annotated.Annotations()
	}

	return ToolAnnotations{}
}

func toolInfo(tool Tool) ToolInfo {
	annotations := toolAnnotations(tool)

	return ToolInfo{Name: ToolName(tool), Title: toolTitle(tool), ReadOnly: annotations.ReadOnly, Annotations: annotations}
}

func toolDefinition(ctx context.Context, tool Tool) message {
	title := toolTitle(tool)
	definition := message{
		"name":        ToolName(tool),
		"title":       title,
		"description": tool.Description(),
		"inputSchema": toolSchema(tool).inputSchema(),
		"annotations": toolAnnotations(tool).message(title),
	}
	if output, ok := tool.(interface{ OutputSchema() Schema }); ok {
		definition["outputSchema"] = output.OutputSchema()
	}
	addPresentation(ctx, definition, tool)
	if linked, ok := tool.(interface{ RendersApp() AppLink }); ok {
		meta, _ := definition["_meta"].(map[string]any)
		definition["_meta"] = withEntry(meta, "ui", linked.RendersApp().message())
	}

	return definition
}

// addPresentation adds the icons and _meta a primitive advertises itself
// with.
func addPresentation(ctx context.Context, definition message, primitive any) {
	if iconed, ok := primitive.(interface{ Icons() []Icon }); ok && len(iconed.Icons()) > 0 {
		definition["icons"] = icons(ctx, iconed.Icons())
	}
	if meta, ok := primitive.(interface{ Meta() map[string]any }); ok && len(meta.Meta()) > 0 {
		definition["_meta"] = meta.Meta()
	}
}

// offered reports whether primitive is offered to the caller of r.
func offered(primitive any, r *Request) bool {
	if registering, ok := primitive.(interface{ ShouldRegister(r *Request) bool }); ok {
		return registering.ShouldRegister(r)
	}

	return true
}
