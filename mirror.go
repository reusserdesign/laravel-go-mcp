package mcp

import (
	"encoding/base64"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// MirroredParameterPrefix starts the name of every header a tool argument is
// mirrored into, as in Mcp-Param-Region.
const MirroredParameterPrefix = "Mcp-Param-"

// mirrorAnnotation is the schema keyword that mirrors an argument into a
// header.
const mirrorAnnotation = "x-mcp-header"

var headerToken = regexp.MustCompile("^[!#$%&'*+\\-.^_`|~0-9A-Za-z]+$")

// MirroredParameter is a tool argument a Streamable HTTP client repeats in an
// Mcp-Param-{Name} header, so gateways can route on it without reading the
// body. A tool's input schema marks it with x-mcp-header, which the header
// struct tag of [SchemaOf] writes.
type MirroredParameter struct {
	// Path leads from the arguments to the value, one property per segment.
	Path []string
	// Name is the header's name without the Mcp-Param- prefix.
	Name string
	// Type is the argument's JSON Schema type: string, integer, number, or
	// boolean.
	Type string
}

// Header is the full header name, such as Mcp-Param-Region.
func (p MirroredParameter) Header() string {
	return MirroredParameterPrefix + p.Name
}

// Value is the argument's value at the parameter's path, or false when it's
// missing or null.
func (p MirroredParameter) Value(arguments map[string]any) (any, bool) {
	var value any = arguments
	for _, segment := range p.Path {
		fields, ok := value.(map[string]any)
		if !ok {
			return nil, false
		}
		if value, ok = fields[segment]; !ok {
			return nil, false
		}
	}

	return value, value != nil
}

// Stringify is value as the header carries it, or false when value isn't of
// the parameter's type.
func (p MirroredParameter) Stringify(value any) (string, bool) {
	switch p.Type {
	case "string":
		text, ok := value.(string)
		return text, ok
	case "boolean":
		flag, ok := value.(bool)
		return strconv.FormatBool(flag), ok
	case "integer":
		number, ok := asFloat(value)
		if !ok || number != math.Trunc(number) || math.Abs(number) > 1<<53-1 {
			return "", false
		}
		return strconv.FormatInt(int64(number), 10), true
	case "number":
		number, ok := asFloat(value)
		if !ok || math.IsInf(number, 0) || math.IsNaN(number) {
			return "", false
		}
		return strconv.FormatFloat(number, 'f', -1, 64), true
	}

	return "", false
}

// Matches reports whether a header value, decoded, carries value.
func (p MirroredParameter) Matches(header string, value any) bool {
	expected, ok := p.Stringify(value)
	if !ok {
		return false
	}
	decoded, _ := DecodeHeaderValue(header)
	if p.Type == "integer" || p.Type == "number" {
		got, err := strconv.ParseFloat(decoded, 64)
		want, _ := strconv.ParseFloat(expected, 64)
		return err == nil && math.Abs(got-want) < 1e-9
	}

	return decoded == expected
}

func asFloat(value any) (float64, bool) {
	switch value := value.(type) {
	case float64:
		return value, true
	case float32:
		return float64(value), true
	case int:
		return float64(value), true
	case int64:
		return float64(value), true
	case int32:
		return float64(value), true
	}

	return 0, false
}

// MirroredParameters lists the arguments a tool's input schema mirrors into
// headers. It fails when an x-mcp-header annotation isn't a header token,
// sits on something other than a string, integer, number, or boolean
// property, sits where a client can't statically reach it, such as inside
// an array's items, or names a header twice.
func MirroredParameters(schema map[string]any) ([]MirroredParameter, error) {
	parameters, err := mirrored(schema, nil)
	if err != nil {
		return nil, err
	}

	seen := map[string]bool{}
	for _, parameter := range parameters {
		name := strings.ToLower(parameter.Name)
		if seen[name] {
			return nil, fmt.Errorf("the [%s] value [%s] is used more than once", mirrorAnnotation, parameter.Name)
		}
		seen[name] = true
	}

	return parameters, nil
}

func mirrored(schema map[string]any, path []string) ([]MirroredParameter, error) {
	var parameters []MirroredParameter
	for key, value := range schema {
		if key == mirrorAnnotation {
			return nil, fmt.Errorf("an [%s] annotation sits outside the statically reachable properties", mirrorAnnotation)
		}
		child, isObject := object(value)
		if key != "properties" {
			if containsAnnotation(value) {
				return nil, fmt.Errorf("an [%s] annotation sits outside the statically reachable properties", mirrorAnnotation)
			}
			continue
		}
		if !isObject {
			continue
		}
		for property, definition := range child {
			fields, ok := object(definition)
			if !ok {
				continue
			}
			childPath := append(append([]string{}, path...), property)
			rest := fields
			if name, annotated := fields[mirrorAnnotation]; annotated {
				parameter, err := mirroredParameter(name, fields["type"], childPath)
				if err != nil {
					return nil, err
				}
				parameters = append(parameters, parameter)
				rest = map[string]any{}
				for key, value := range fields {
					if key != mirrorAnnotation {
						rest[key] = value
					}
				}
			}
			nested, err := mirrored(rest, childPath)
			if err != nil {
				return nil, err
			}
			parameters = append(parameters, nested...)
		}
	}

	return parameters, nil
}

func mirroredParameter(name, kind any, path []string) (MirroredParameter, error) {
	pointer := "/" + strings.Join(path, "/")
	header, ok := name.(string)
	if !ok || !headerToken.MatchString(header) {
		return MirroredParameter{}, fmt.Errorf("the [%s] value on [%s] is not a valid header name token", mirrorAnnotation, pointer)
	}
	switch kind {
	case "string", "integer", "number", "boolean":
	default:
		return MirroredParameter{}, fmt.Errorf("the [%s] annotation on [%s] must sit on a string, integer, number, or boolean", mirrorAnnotation, pointer)
	}

	return MirroredParameter{Path: path, Name: header, Type: kind.(string)}, nil
}

func containsAnnotation(value any) bool {
	switch value := value.(type) {
	case map[string]any:
		for key, child := range value {
			if key == mirrorAnnotation || containsAnnotation(child) {
				return true
			}
		}
	case Schema:
		return containsAnnotation(map[string]any(value))
	case []any:
		for _, child := range value {
			if containsAnnotation(child) {
				return true
			}
		}
	}

	return false
}

// MirroredHeaders are the Mcp-Param-* headers a client sends with a tools/call
// of a tool with schema and arguments, with values encoded by
// [EncodeHeaderValue].
func MirroredHeaders(schema map[string]any, arguments map[string]any) (map[string]string, error) {
	parameters, err := MirroredParameters(schema)
	if err != nil {
		return nil, err
	}

	headers := map[string]string{}
	for _, parameter := range parameters {
		value, present := parameter.Value(arguments)
		if !present {
			continue
		}
		text, ok := parameter.Stringify(value)
		if !ok {
			return nil, fmt.Errorf("the [/%s] argument cannot be mirrored into the [%s] header as a [%s]", strings.Join(parameter.Path, "/"), parameter.Header(), parameter.Type)
		}
		headers[parameter.Header()] = EncodeHeaderValue(text)
	}

	return headers, nil
}

// EncodeHeaderValue is value as an Mcp-Name or Mcp-Param-* header carries it:
// as written when it's printable ASCII without surrounding spaces, and as
// =?base64?…?= otherwise.
func EncodeHeaderValue(value string) string {
	if !strings.HasPrefix(value, "=?base64?") && printableHeader(value) {
		return value
	}

	return "=?base64?" + base64.StdEncoding.EncodeToString([]byte(value)) + "?="
}

func printableHeader(value string) bool {
	if value == "" {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if c < 0x20 && c != '\t' || c > 0x7e {
			return false
		}
	}

	return value[0] != ' ' && value[0] != '\t' && value[len(value)-1] != ' ' && value[len(value)-1] != '\t'
}

// DecodeHeaderValue reads a header value, decoding the =?base64?…?= form
// clients use for values that aren't plain ASCII. It reports false when the
// encoding is broken.
func DecodeHeaderValue(value string) (string, bool) {
	rest, encoded := strings.CutPrefix(value, "=?base64?")
	rest, closed := strings.CutSuffix(rest, "?=")
	if !encoded || !closed {
		return value, true
	}
	decoded, err := base64.StdEncoding.DecodeString(rest)
	if err != nil || !utf8.Valid(decoded) {
		return "", false
	}

	return string(decoded), true
}

// safeHeader reports whether a header value has only visible ASCII, spaces,
// and tabs, as MCP headers must.
func safeHeader(value string) bool {
	for i := 0; i < len(value); i++ {
		if c := value[i]; c < 0x20 && c != '\t' || c > 0x7e {
			return false
		}
	}

	return true
}
