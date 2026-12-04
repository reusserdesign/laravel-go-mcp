package mcp

import (
	"fmt"
	"strings"
)

// URITemplate is a level 1 RFC 6570 URI template, such as
// file://users/{user}/files/{file}. Each {variable} matches one path segment:
// any characters except a slash.
type URITemplate struct {
	template string
	parts    []templatePart
}

type templatePart struct {
	text     string
	variable bool
}

// ParseURITemplate reads a template. It fails when a { isn't closed, or a
// variable is empty or follows another with nothing between them, since such
// a template couldn't match a URI unambiguously.
func ParseURITemplate(template string) (URITemplate, error) {
	var parts []templatePart
	rest := template

	for {
		start := strings.IndexByte(rest, '{')
		if start < 0 {
			break
		}
		if start > 0 {
			parts = append(parts, templatePart{text: rest[:start]})
		}
		end := strings.IndexByte(rest[start:], '}')
		if end < 0 {
			return URITemplate{}, fmt.Errorf("the URI template `%s` doesn't close a `{`", template)
		}
		name := rest[start+1 : start+end]
		if name == "" {
			return URITemplate{}, fmt.Errorf("the URI template `%s` has an empty variable", template)
		}
		if len(parts) > 0 && parts[len(parts)-1].variable {
			return URITemplate{}, fmt.Errorf("the URI template `%s` has two variables with nothing between them", template)
		}
		parts = append(parts, templatePart{text: name, variable: true})
		rest = rest[start+end+1:]
	}
	if rest != "" {
		parts = append(parts, templatePart{text: rest})
	}

	return URITemplate{template: template, parts: parts}, nil
}

func (t URITemplate) String() string {
	return t.template
}

// Variables are the template's variable names, in order.
func (t URITemplate) Variables() []string {
	var names []string
	for _, part := range t.parts {
		if part.variable {
			names = append(names, part.text)
		}
	}

	return names
}

// Match returns the variables uri fills in, and whether uri matches the
// template at all.
func (t URITemplate) Match(uri string) (map[string]string, bool) {
	variables := map[string]string{}
	rest := uri

	for i, part := range t.parts {
		if !part.variable {
			var ok bool
			if rest, ok = strings.CutPrefix(rest, part.text); !ok {
				return nil, false
			}
			continue
		}

		end := len(rest)
		if i+1 < len(t.parts) {
			if end = strings.Index(rest, t.parts[i+1].text); end < 0 {
				return nil, false
			}
		}
		value := rest[:end]
		if value == "" || strings.Contains(value, "/") {
			return nil, false
		}
		variables[part.text] = value
		rest = rest[end:]
	}

	return variables, rest == ""
}

// Expand is the URI the template gives for variables, leaving unknown
// variables as written.
func (t URITemplate) Expand(variables map[string]string) string {
	var uri strings.Builder
	for _, part := range t.parts {
		value, ok := variables[part.text]
		switch {
		case !part.variable:
			uri.WriteString(part.text)
		case ok:
			uri.WriteString(value)
		default:
			uri.WriteString("{" + part.text + "}")
		}
	}

	return uri.String()
}
