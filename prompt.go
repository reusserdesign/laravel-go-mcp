package mcp

import "context"

// Prompt is a reusable conversation template a user can pick in their
// client:
//
//	type DescribeWeatherPrompt struct{}
//
//	func (DescribeWeatherPrompt) Description() string {
//		return "Explains the weather for a location in a given tone."
//	}
//
//	func (DescribeWeatherPrompt) Arguments() []mcp.Argument {
//		return []mcp.Argument{{Name: "tone", Description: "The tone to use, such as formal or humorous.", Required: true}}
//	}
//
//	func (DescribeWeatherPrompt) Handle(r *mcp.Request) (*mcp.Response, error) {
//		tone := r.String("tone")
//
//		return mcp.Many(
//			mcp.TextContent("You are a weather assistant. Answer in a " + tone + " tone.").AsAssistant(),
//			mcp.TextContent("What is the weather like in New York City?"),
//		), nil
//	}
//
// A prompt may also define any of these methods:
//
//	Name() string           // Defaults to the kebab-cased type name without a Prompt suffix.
//	Title() string          // Defaults to the type name's words.
//	Arguments() []mcp.Argument
//	Icons() []mcp.Icon
//	Meta() map[string]any
//	ShouldRegister(r *mcp.Request) bool
//	Complete(argument, value string, context map[string]string) []string // Suggestions for an argument.
//
// An error from Handle, or an [Error] response, becomes a JSON-RPC error.
type Prompt interface {
	Description() string
	Handle(r *Request) (*Response, error)
}

// Argument is an argument a prompt is filled in with. Prompt arguments are
// always strings.
type Argument struct {
	Name        string
	Title       string
	Description string
	Required    bool
}

// PromptName is the name prompt is gotten by.
func PromptName(prompt Prompt) string {
	if named, ok := prompt.(interface{ Name() string }); ok {
		return named.Name()
	}

	return kebabName(typeName(prompt), "Prompt")
}

func promptTitle(prompt Prompt) string {
	if titled, ok := prompt.(interface{ Title() string }); ok {
		return titled.Title()
	}

	return headline(typeName(prompt))
}

func promptDefinition(ctx context.Context, prompt Prompt) message {
	arguments := []message{}
	if argued, ok := prompt.(interface{ Arguments() []Argument }); ok {
		for _, argument := range argued.Arguments() {
			definition := message{"name": argument.Name, "description": argument.Description, "required": argument.Required}
			if argument.Title != "" {
				definition["title"] = argument.Title
			}
			arguments = append(arguments, definition)
		}
	}

	definition := message{
		"name":        PromptName(prompt),
		"title":       promptTitle(prompt),
		"description": prompt.Description(),
		"arguments":   arguments,
	}
	addPresentation(ctx, definition, prompt)

	return definition
}
