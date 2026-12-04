package mcp

import (
	"encoding/json/jsontext"
	"maps"
	"reflect"
	"strconv"
	"strings"
	"time"
)

// Schema is a JSON Schema, such as a tool's input or output schema. Derive
// one from a struct with [SchemaOf], or write one out:
//
//	mcp.Schema{
//		"type": "object",
//		"properties": map[string]any{"location": map[string]any{"type": "string"}},
//		"required": []string{"location"},
//	}
type Schema map[string]any

// SchemaOf derives the JSON Schema of T from its fields and their tags:
//
//	type WeatherInput struct {
//		Location string `json:"location" description:"The city to get the weather for."`
//		Units    string `json:"units,omitzero" enum:"celsius,fahrenheit" default:"celsius"`
//		Days     int    `json:"days,omitzero" min:"1" max:"14"`
//	}
//
// A field is required unless its json tag has omitempty or omitzero. These
// tags add keywords to a field's schema:
//
//   - description and title.
//   - enum: the values allowed, separated by commas.
//   - default: the value used when the argument is left out.
//   - min and max: a number's least and greatest value, a string's shortest
//     and longest length, or an array's fewest and most items.
//   - format, such as email, uri, date-time, or uuid, and pattern, a regular
//     expression a string must match.
//   - header: mirror the argument into the Mcp-Param-{header} header of
//     Streamable HTTP requests, so gateways may route on it. Only strings,
//     numbers, and booleans directly in the input may be mirrored.
func SchemaOf[T any]() Schema {
	return Schema(schemaFor(reflect.TypeFor[T](), map[reflect.Type]bool{}))
}

var (
	timeType     = reflect.TypeFor[time.Time]()
	rawValueType = reflect.TypeFor[jsontext.Value]()
)

func schemaFor(t reflect.Type, seen map[reflect.Type]bool) map[string]any {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}

	switch {
	case t == timeType:
		return map[string]any{"type": "string", "format": "date-time"}
	case t.Kind() == reflect.Interface || t == rawValueType:
		return map[string]any{}
	}

	switch t.Kind() {
	case reflect.String:
		return map[string]any{"type": "string"}
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return map[string]any{"type": "integer"}
	case reflect.Float32, reflect.Float64:
		return map[string]any{"type": "number"}
	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() == reflect.Uint8 {
			return map[string]any{"type": "string", "contentEncoding": "base64"}
		}
		return map[string]any{"type": "array", "items": schemaFor(t.Elem(), seen)}
	case reflect.Map:
		return map[string]any{"type": "object", "additionalProperties": schemaFor(t.Elem(), seen)}
	case reflect.Struct:
		if seen[t] {
			return map[string]any{"type": "object"}
		}
		seen[t] = true
		defer delete(seen, t)

		return objectSchema(t, seen)
	}

	return map[string]any{}
}

func objectSchema(t reflect.Type, seen map[reflect.Type]bool) map[string]any {
	properties := map[string]any{}
	var required []string

	for field := range t.Fields() {
		if !field.IsExported() {
			continue
		}
		name, options, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name == "-" && options == "" {
			continue
		}
		if field.Anonymous && name == "" && field.Type.Kind() == reflect.Struct {
			embedded := schemaFor(field.Type, seen)
			maps.Copy(properties, embedded["properties"].(map[string]any))
			if names, ok := embedded["required"].([]string); ok {
				required = append(required, names...)
			}
			continue
		}
		if name == "" {
			name = field.Name
		}

		properties[name] = fieldSchema(field, seen)
		if !strings.Contains(options, "omitempty") && !strings.Contains(options, "omitzero") {
			required = append(required, name)
		}
	}

	schema := map[string]any{"type": "object", "properties": properties}
	if len(required) > 0 {
		schema["required"] = required
	}

	return schema
}

func fieldSchema(field reflect.StructField, seen map[reflect.Type]bool) map[string]any {
	schema := schemaFor(field.Type, seen)
	kind, _ := schema["type"].(string)
	tag := field.Tag

	for _, keyword := range []string{"title", "description", "format", "pattern"} {
		if value, ok := tag.Lookup(keyword); ok {
			schema[keyword] = value
		}
	}
	if header, ok := tag.Lookup("header"); ok {
		schema["x-mcp-header"] = header
	}
	if values, ok := tag.Lookup("enum"); ok {
		var allowed []any
		for value := range strings.SplitSeq(values, ",") {
			allowed = append(allowed, typed(kind, strings.TrimSpace(value)))
		}
		schema["enum"] = allowed
	}
	if value, ok := tag.Lookup("default"); ok {
		schema["default"] = typed(kind, value)
	}
	if value, ok := tag.Lookup("min"); ok {
		schema[bound(kind, "min")] = typed("number", value)
	}
	if value, ok := tag.Lookup("max"); ok {
		schema[bound(kind, "max")] = typed("number", value)
	}

	return schema
}

// bound is the keyword that bounds a value of kind: a number's value, a
// string's length, an array's items, or an object's properties.
func bound(kind, side string) string {
	switch kind {
	case "string":
		return side + "Length"
	case "array":
		return side + "Items"
	case "object":
		return side + "Properties"
	}
	if side == "min" {
		return "minimum"
	}

	return "maximum"
}

// typed is a tag's text as a value of the schema's kind.
func typed(kind, text string) any {
	switch kind {
	case "integer", "number":
		if number, err := strconv.ParseFloat(text, 64); err == nil {
			return number
		}
	case "boolean":
		if flag, err := strconv.ParseBool(text); err == nil {
			return flag
		}
	}

	return text
}

// object is value as a JSON object, whether a Schema or a plain map.
func object(value any) (map[string]any, bool) {
	switch value := value.(type) {
	case Schema:
		return value, true
	case map[string]any:
		return value, true
	}

	return nil, false
}

// inputSchema is the schema as tools must advertise their input: an object,
// with properties even when it has none.
func (s Schema) inputSchema() map[string]any {
	schema := maps.Clone(map[string]any(s))
	if schema == nil {
		schema = map[string]any{}
	}
	if _, ok := schema["type"]; !ok {
		schema["type"] = "object"
	}
	if _, ok := schema["properties"]; !ok {
		schema["properties"] = map[string]any{}
	}

	return schema
}

// headers lists the arguments mirrored into Mcp-Param headers, as header
// name and property name pairs.
func (s Schema) headers() [][2]string {
	properties, _ := object(s["properties"])
	var headers [][2]string
	for property, schema := range properties {
		fields, _ := object(schema)
		if header, ok := fields["x-mcp-header"].(string); ok {
			headers = append(headers, [2]string{header, property})
		}
	}

	return headers
}
