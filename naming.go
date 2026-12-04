package mcp

import (
	"reflect"
	"strings"
	"unicode"
)

// typeName is the name of value's type without its package or type
// arguments: a *CurrentWeatherTool gives CurrentWeatherTool.
func typeName(value any) string {
	t := reflect.TypeOf(value)
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil {
		return ""
	}
	name, _, _ := strings.Cut(t.Name(), "[")

	return name
}

// words splits a type name into words: CurrentWeatherTool gives Current,
// Weather, Tool, and HTTPStatus gives HTTP, Status.
func words(name string) []string {
	runes := []rune(name)
	var words []string
	var current []rune

	for i, r := range runes {
		if r == '_' || r == '-' || r == ' ' {
			if len(current) > 0 {
				words, current = append(words, string(current)), nil
			}
			continue
		}

		startsWord := false
		if unicode.IsUpper(r) && i > 0 {
			previous := runes[i-1]
			nextIsLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
			startsWord = unicode.IsLower(previous) || unicode.IsDigit(previous) || unicode.IsUpper(previous) && nextIsLower
		}
		if startsWord && len(current) > 0 {
			words, current = append(words, string(current)), nil
		}
		current = append(current, r)
	}
	if len(current) > 0 {
		words = append(words, string(current))
	}

	return words
}

// kebabName is the name a primitive is advertised under: the kebab-cased type
// name without suffix. CurrentWeatherTool becomes current-weather.
func kebabName(name, suffix string) string {
	if trimmed, ok := strings.CutSuffix(name, suffix); ok && trimmed != "" {
		name = trimmed
	}

	return strings.ToLower(strings.Join(words(name), "-"))
}

// headline is the title a primitive is shown with: the type name's words.
// CurrentWeatherTool becomes Current Weather Tool.
func headline(name string) string {
	parts := words(name)
	for i, word := range parts {
		runes := []rune(word)
		runes[0] = unicode.ToUpper(runes[0])
		parts[i] = string(runes)
	}

	return strings.Join(parts, " ")
}
