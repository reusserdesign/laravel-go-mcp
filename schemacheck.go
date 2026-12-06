package mcp

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"
)

// checkArguments describes how arguments break the tool's input schema:
// types, required properties, enums, bounds, patterns, and additional
// properties, the keywords tool schemas use. It returns nil when they fit.
// Keywords it doesn't know, such as $ref or oneOf, are ignored.
func checkArguments(schema map[string]any, arguments map[string]any) []string {
	var problems []string
	checkValue(schema, arguments, "", &problems)

	return problems
}

func checkValue(schema map[string]any, value any, at string, problems *[]string) {
	name := at
	if name == "" {
		name = "The arguments"
	} else {
		name = "The " + at + " argument"
	}
	fail := func(format string, args ...any) {
		*problems = append(*problems, name+" "+fmt.Sprintf(format, args...)+".")
	}

	if kind, ok := schema["type"]; ok && !matchesType(kind, value) {
		fail("must be %s", describeType(kind))
		return
	}
	if allowed, ok := schema["enum"].([]any); ok && !slices.ContainsFunc(allowed, func(option any) bool { return equalJSON(option, value) }) {
		fail("must be one of %v", allowed)
	}

	switch value := value.(type) {
	case string:
		length := float64(utf8.RuneCountInString(value))
		if limit, ok := number(schema["minLength"]); ok && length < limit {
			fail("must be at least %v characters", limit)
		}
		if limit, ok := number(schema["maxLength"]); ok && length > limit {
			fail("must not be greater than %v characters", limit)
		}
		if pattern, ok := schema["pattern"].(string); ok {
			if compiled, err := regexp.Compile(pattern); err == nil && !compiled.MatchString(value) {
				fail("format is invalid")
			}
		}
	case float64:
		if limit, ok := number(schema["minimum"]); ok && value < limit {
			fail("must be at least %v", limit)
		}
		if limit, ok := number(schema["maximum"]); ok && value > limit {
			fail("must not be greater than %v", limit)
		}
	case []any:
		if limit, ok := number(schema["minItems"]); ok && float64(len(value)) < limit {
			fail("must have at least %v items", limit)
		}
		if limit, ok := number(schema["maxItems"]); ok && float64(len(value)) > limit {
			fail("must not have more than %v items", limit)
		}
		if items, ok := object(schema["items"]); ok {
			for i, item := range value {
				checkValue(items, item, joinArgument(at, fmt.Sprint(i)), problems)
			}
		}
	case map[string]any:
		properties, _ := object(schema["properties"])
		for _, required := range requiredNames(schema["required"]) {
			if _, present := value[required]; !present {
				*problems = append(*problems, "The "+joinArgument(at, required)+" argument is required.")
			}
		}
		keys := make([]string, 0, len(value))
		for key := range value {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if property, ok := object(properties[key]); ok {
				checkValue(property, value[key], joinArgument(at, key), problems)
				continue
			}
			if schema["additionalProperties"] == false {
				*problems = append(*problems, "The "+joinArgument(at, key)+" argument isn't allowed.")
			} else if additional, ok := object(schema["additionalProperties"]); ok {
				checkValue(additional, value[key], joinArgument(at, key), problems)
			}
		}
	}
}

func joinArgument(at, key string) string {
	if at == "" {
		return key
	}

	return at + "." + key
}

func requiredNames(value any) []string {
	switch value := value.(type) {
	case []string:
		return value
	case []any:
		var names []string
		for _, name := range value {
			if text, ok := name.(string); ok {
				names = append(names, text)
			}
		}
		return names
	}

	return nil
}

func number(value any) (float64, bool) {
	return asFloat(value)
}

func matchesType(kind, value any) bool {
	switch kind := kind.(type) {
	case string:
		return isType(kind, value)
	case []any:
		return slices.ContainsFunc(kind, func(each any) bool { name, _ := each.(string); return isType(name, value) })
	case []string:
		return slices.ContainsFunc(kind, func(name string) bool { return isType(name, value) })
	}

	return true
}

func isType(kind string, value any) bool {
	switch kind {
	case "string":
		_, ok := value.(string)
		return ok
	case "number":
		_, ok := value.(float64)
		return ok
	case "integer":
		number, ok := value.(float64)
		return ok && number == math.Trunc(number)
	case "boolean":
		_, ok := value.(bool)
		return ok
	case "array":
		_, ok := value.([]any)
		return ok
	case "object":
		_, ok := value.(map[string]any)
		return ok
	case "null":
		return value == nil
	}

	return true
}

func describeType(kind any) string {
	articles := map[string]string{"string": "a string", "number": "a number", "integer": "an integer", "boolean": "true or false", "array": "a list", "object": "an object", "null": "null"}
	switch kind := kind.(type) {
	case string:
		return articles[kind]
	case []any:
		var names []string
		for _, each := range kind {
			name, _ := each.(string)
			names = append(names, articles[name])
		}
		return strings.Join(names, " or ")
	case []string:
		var names []string
		for _, name := range kind {
			names = append(names, articles[name])
		}
		return strings.Join(names, " or ")
	}

	return fmt.Sprint(kind)
}

func equalJSON(a, b any) bool {
	return string(encode(a)) == string(encode(b))
}
