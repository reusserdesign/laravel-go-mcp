package mcp

import (
	"encoding/json/v2"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// The frontmatter of a SKILL.md is YAML. This reads the subset skills use:
// block mappings and sequences, flow sequences and mappings, plain, quoted
// and block scalars, and comments. Anchors, aliases, tags, and multiple
// documents are refused rather than misread.

var frontmatterBlock = regexp.MustCompile(`(?s)\A(?:\x{FEFF})?---\r?\n(.*?)\r?\n---(?:\r?\n|\z)`)

// parseFrontmatter reads the YAML frontmatter at the start of a SKILL.md.
func parseFrontmatter(contents string) (map[string]any, error) {
	match := frontmatterBlock.FindStringSubmatch(contents)
	if match == nil {
		return nil, fmt.Errorf("the SKILL.md file must start with a YAML frontmatter block")
	}

	return parseYAML(match[1])
}

type yamlLine struct {
	number int
	indent int
	text   string // without indentation or a trailing comment
	raw    string // the whole line, for block scalars
}

type yamlParser struct {
	lines []yamlLine
	at    int
}

func parseYAML(source string) (map[string]any, error) {
	p := &yamlParser{}
	for i, raw := range strings.Split(strings.ReplaceAll(source, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimLeft(raw, " ")
		if strings.HasPrefix(trimmed, "\t") {
			return nil, fmt.Errorf("line %d is indented with a tab", i+1)
		}
		p.lines = append(p.lines, yamlLine{number: i + 1, indent: len(raw) - len(trimmed), text: strings.TrimRight(stripComment(trimmed), " \t"), raw: raw})
	}

	p.skipBlank()
	if p.at == len(p.lines) {
		return map[string]any{}, nil
	}
	value, err := p.block(p.lines[p.at].indent)
	if err != nil {
		return nil, err
	}
	if p.skipBlank(); p.at < len(p.lines) {
		return nil, fmt.Errorf("line %d is indented less than the line before it", p.lines[p.at].number)
	}
	mapping, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("the frontmatter must be a YAML mapping")
	}

	return mapping, nil
}

// stripComment removes a # comment that isn't inside quotes.
func stripComment(text string) string {
	var quote byte
	for i := 0; i < len(text); i++ {
		switch c := text[i]; {
		case quote != 0:
			if c == quote {
				if quote == '\'' && i+1 < len(text) && text[i+1] == '\'' {
					i++
					continue
				}
				quote = 0
			} else if c == '\\' && quote == '"' {
				i++
			}
		case c == '"' || c == '\'':
			if i == 0 || strings.ContainsRune(" \t[{,:-", rune(text[i-1])) {
				quote = c
			}
		case c == '#' && (i == 0 || text[i-1] == ' ' || text[i-1] == '\t'):
			return text[:i]
		}
	}

	return text
}

func (p *yamlParser) skipBlank() {
	for p.at < len(p.lines) && p.lines[p.at].text == "" {
		p.at++
	}
}

// block reads the mapping or sequence whose lines are at indent.
func (p *yamlParser) block(indent int) (any, error) {
	line := p.lines[p.at]
	if line.text == "-" || strings.HasPrefix(line.text, "- ") {
		return p.sequence(indent)
	}

	return p.mapping(indent)
}

func (p *yamlParser) mapping(indent int) (map[string]any, error) {
	mapping := map[string]any{}
	for p.skipBlank(); p.at < len(p.lines); p.skipBlank() {
		line := p.lines[p.at]
		if line.indent < indent {
			break
		}
		if line.indent > indent {
			return nil, fmt.Errorf("line %d is indented more than the mapping it's in", line.number)
		}
		key, rest, err := splitKey(line)
		if err != nil {
			return nil, err
		}
		if _, exists := mapping[key]; exists {
			return nil, fmt.Errorf("line %d repeats the key %q", line.number, key)
		}
		p.at++
		if mapping[key], err = p.value(rest, indent, line); err != nil {
			return nil, err
		}
	}

	return mapping, nil
}

func (p *yamlParser) sequence(indent int) ([]any, error) {
	items := []any{}
	for p.skipBlank(); p.at < len(p.lines); p.skipBlank() {
		line := p.lines[p.at]
		if line.indent < indent {
			break
		}
		if line.indent > indent {
			return nil, fmt.Errorf("line %d doesn't continue the sequence", line.number)
		}
		if line.text != "-" && !strings.HasPrefix(line.text, "- ") {
			break
		}
		rest := strings.TrimSpace(strings.TrimPrefix(line.text, "-"))
		if _, _, err := splitKey(yamlLine{text: rest, number: line.number}); err == nil && rest != "" && rest[0] != '"' && rest[0] != '\'' && rest[0] != '[' && rest[0] != '{' {
			// "- key: value" starts a mapping whose keys line up after the dash.
			nested := len(line.raw) - len(strings.TrimLeft(strings.TrimPrefix(strings.TrimLeft(line.raw, " "), "-"), " "))
			p.lines[p.at] = yamlLine{number: line.number, indent: nested, text: rest, raw: line.raw}
			item, err := p.mapping(nested)
			if err != nil {
				return nil, err
			}
			items = append(items, item)
			continue
		}
		p.at++
		item, err := p.value(rest, indent, line)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}

	return items, nil
}

// value reads what follows a key or a dash: a scalar on the line, a block
// scalar, or a nested block on the following lines.
func (p *yamlParser) value(rest string, indent int, line yamlLine) (any, error) {
	switch {
	case rest == "":
		p.skipBlank()
		if p.at < len(p.lines) {
			next := p.lines[p.at]
			if next.indent > indent || next.indent == indent && (next.text == "-" || strings.HasPrefix(next.text, "- ")) {
				return p.block(next.indent)
			}
		}
		return nil, nil
	case rest[0] == '|' || rest[0] == '>':
		return p.blockScalar(rest, indent, line)
	case rest[0] == '&' || rest[0] == '*' || rest[0] == '!':
		return nil, fmt.Errorf("line %d uses anchors, aliases, or tags, which skills don't support", line.number)
	}

	// A plain scalar may continue on more indented lines.
	for p.at < len(p.lines) && p.lines[p.at].text != "" && p.lines[p.at].indent > indent && rest[0] != '"' && rest[0] != '\'' && rest[0] != '[' && rest[0] != '{' {
		next := p.lines[p.at].text
		if strings.Contains(next, ": ") || strings.HasSuffix(next, ":") {
			return nil, fmt.Errorf("line %d is indented more than the mapping it's in", p.lines[p.at].number)
		}
		rest += " " + next
		p.at++
	}

	value, remainder, err := flowValue(rest, line.number)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(remainder) != "" {
		return nil, fmt.Errorf("line %d has text after its value", line.number)
	}

	return value, nil
}

// blockScalar reads a | or > scalar and its indented lines.
func (p *yamlParser) blockScalar(header string, indent int, line yamlLine) (string, error) {
	folded := header[0] == '>'
	chomp := strings.TrimSpace(header[1:])
	if chomp != "" && chomp != "-" && chomp != "+" {
		return "", fmt.Errorf("line %d has a block scalar indicator this reader doesn't support", line.number)
	}

	var body []string
	blockIndent := -1
	for p.at < len(p.lines) {
		next := p.lines[p.at]
		content := strings.TrimLeft(next.raw, " ")
		if content == "" {
			body = append(body, "")
			p.at++
			continue
		}
		if next.indent <= indent {
			break
		}
		if blockIndent < 0 {
			blockIndent = next.indent
		}
		if next.indent < blockIndent {
			break
		}
		body = append(body, next.raw[blockIndent:])
		p.at++
	}

	trailing := 0
	for len(body) > 0 && body[len(body)-1] == "" {
		body = body[:len(body)-1]
		trailing++
	}

	var text string
	if folded {
		var b strings.Builder
		for i, part := range body {
			if i > 0 {
				previous := body[i-1]
				switch {
				case part == "":
					b.WriteString("\n")
				case previous == "":
				case strings.HasPrefix(part, " ") || strings.HasPrefix(previous, " "):
					b.WriteString("\n")
				default:
					b.WriteString(" ")
				}
			}
			b.WriteString(part)
		}
		text = b.String()
	} else {
		text = strings.Join(body, "\n")
	}

	switch chomp {
	case "-":
		return text, nil
	case "+":
		return text + strings.Repeat("\n", trailing+1), nil
	}
	if len(body) == 0 {
		return "", nil
	}

	return text + "\n", nil
}

// splitKey splits "key: rest" into its key and the rest of the line.
func splitKey(line yamlLine) (string, string, error) {
	text := line.text
	if text == "" {
		return "", "", fmt.Errorf("line %d is empty", line.number)
	}
	if text[0] == '"' || text[0] == '\'' {
		key, rest, err := quoted(text, line.number)
		if err != nil {
			return "", "", err
		}
		rest = strings.TrimLeft(rest, " ")
		if !strings.HasPrefix(rest, ":") {
			return "", "", fmt.Errorf("line %d isn't a key and value", line.number)
		}
		return key, strings.TrimSpace(rest[1:]), nil
	}

	for i := 0; i < len(text); i++ {
		if text[i] == ':' && (i+1 == len(text) || text[i+1] == ' ') {
			key := strings.TrimSpace(text[:i])
			if key == "" || strings.ContainsAny(key[:1], "-[]{},&*!|>%@`") {
				break
			}
			return key, strings.TrimSpace(text[i+1:]), nil
		}
	}

	return "", "", fmt.Errorf("line %d isn't a key and value", line.number)
}

// flowValue reads a scalar, [sequence], or {mapping} from the start of text,
// and returns what follows it.
func flowValue(text string, number int) (any, string, error) {
	text = strings.TrimLeft(text, " ")
	switch {
	case text == "":
		return nil, "", nil
	case text[0] == '"' || text[0] == '\'':
		return quotedValue(text, number)
	case text[0] == '[':
		return flowSequence(text[1:], number)
	case text[0] == '{':
		return flowMapping(text[1:], number)
	}

	return plainScalar(text), "", nil
}

func quotedValue(text string, number int) (any, string, error) {
	value, rest, err := quoted(text, number)
	return value, rest, err
}

func flowSequence(text string, number int) (any, string, error) {
	items := []any{}
	for {
		text = strings.TrimLeft(text, " ")
		if strings.HasPrefix(text, "]") {
			return items, text[1:], nil
		}
		item, rest, err := flowItem(text, number, "],")
		if err != nil {
			return nil, "", err
		}
		items = append(items, item)
		rest = strings.TrimLeft(rest, " ")
		switch {
		case strings.HasPrefix(rest, ","):
			text = rest[1:]
		case strings.HasPrefix(rest, "]"):
			return items, rest[1:], nil
		default:
			return nil, "", fmt.Errorf("line %d has an unclosed [", number)
		}
	}
}

func flowMapping(text string, number int) (any, string, error) {
	mapping := map[string]any{}
	for {
		text = strings.TrimLeft(text, " ")
		if strings.HasPrefix(text, "}") {
			return mapping, text[1:], nil
		}
		colon := strings.Index(text, ":")
		if colon < 0 {
			return nil, "", fmt.Errorf("line %d has a { entry without a key", number)
		}
		key := strings.TrimSpace(text[:colon])
		if unquoted, _, err := quoted(key, number); err == nil && key != "" && (key[0] == '"' || key[0] == '\'') {
			key = unquoted
		}
		value, rest, err := flowItem(text[colon+1:], number, "},")
		if err != nil {
			return nil, "", err
		}
		mapping[key] = value
		rest = strings.TrimLeft(rest, " ")
		switch {
		case strings.HasPrefix(rest, ","):
			text = rest[1:]
		case strings.HasPrefix(rest, "}"):
			return mapping, rest[1:], nil
		default:
			return nil, "", fmt.Errorf("line %d has an unclosed {", number)
		}
	}
}

// flowItem reads one item of a flow collection, which ends at any of stops.
func flowItem(text string, number int, stops string) (any, string, error) {
	text = strings.TrimLeft(text, " ")
	if text != "" && strings.ContainsRune("\"'[{", rune(text[0])) {
		return flowValue(text, number)
	}
	end := strings.IndexAny(text, stops)
	if end < 0 {
		return nil, "", fmt.Errorf("line %d has an unclosed flow collection", number)
	}

	return plainScalar(strings.TrimSpace(text[:end])), text[end:], nil
}

// quoted reads a single- or double-quoted string from the start of text.
func quoted(text string, number int) (string, string, error) {
	quote := text[0]
	if quote == '\'' {
		var b strings.Builder
		for i := 1; i < len(text); i++ {
			if text[i] == '\'' {
				if i+1 < len(text) && text[i+1] == '\'' {
					b.WriteByte('\'')
					i++
					continue
				}
				return b.String(), text[i+1:], nil
			}
			b.WriteByte(text[i])
		}
		return "", "", fmt.Errorf("line %d has an unclosed quote", number)
	}

	for i := 1; i < len(text); i++ {
		switch text[i] {
		case '\\':
			i++
		case '"':
			value, err := unescapeYAML(text[1:i])
			if err != nil {
				return "", "", fmt.Errorf("line %d: %w", number, err)
			}
			return value, text[i+1:], nil
		}
	}

	return "", "", fmt.Errorf("line %d has an unclosed quote", number)
}

// unescapeYAML reads the escapes of a double-quoted scalar.
func unescapeYAML(text string) (string, error) {
	var b strings.Builder
	for i := 0; i < len(text); i++ {
		if text[i] != '\\' {
			b.WriteByte(text[i])
			continue
		}
		i++
		if i == len(text) {
			return "", fmt.Errorf("a quoted string ends with a backslash")
		}
		switch c := text[i]; c {
		case '0':
			b.WriteByte(0)
		case 'a':
			b.WriteByte('\a')
		case 'b':
			b.WriteByte('\b')
		case 't', '\t':
			b.WriteByte('\t')
		case 'n':
			b.WriteByte('\n')
		case 'v':
			b.WriteByte('\v')
		case 'f':
			b.WriteByte('\f')
		case 'r':
			b.WriteByte('\r')
		case 'e':
			b.WriteByte(0x1b)
		case ' ', '"', '/', '\\':
			b.WriteByte(c)
		case 'N':
			b.WriteString("\u0085")
		case '_':
			b.WriteString(" ")
		case 'x', 'u', 'U':
			size := map[byte]int{'x': 2, 'u': 4, 'U': 8}[c]
			if i+1+size > len(text) {
				return "", fmt.Errorf("a quoted string has a short \\%c escape", c)
			}
			code, err := strconv.ParseUint(text[i+1:i+1+size], 16, 32)
			if err != nil {
				return "", fmt.Errorf("a quoted string has a bad \\%c escape", c)
			}
			b.WriteRune(rune(code))
			i += size
		default:
			return "", fmt.Errorf("a quoted string has an unknown escape \\%c", c)
		}
	}

	return b.String(), nil
}

var (
	yamlInteger = regexp.MustCompile(`^[-+]?(?:0|[1-9][0-9_]*)$`)
	yamlFloat   = regexp.MustCompile(`^[-+]?(?:\.[0-9]+|[0-9][0-9_]*(?:\.[0-9_]*)?)(?:[eE][-+]?[0-9]+)?$`)
)

// plainScalar is an unquoted scalar as YAML 1.2's core schema reads it.
func plainScalar(text string) any {
	switch text {
	case "", "~", "null", "Null", "NULL":
		return nil
	case "true", "True", "TRUE":
		return true
	case "false", "False", "FALSE":
		return false
	}
	if yamlInteger.MatchString(text) {
		if number, err := strconv.ParseInt(strings.ReplaceAll(text, "_", ""), 10, 64); err == nil {
			return number
		}
	}
	if yamlFloat.MatchString(text) {
		if number, err := strconv.ParseFloat(strings.ReplaceAll(text, "_", ""), 64); err == nil {
			return number
		}
	}

	return text
}

// yamlString is text as a YAML scalar: plain when that reads back as the
// same string, double-quoted otherwise.
func yamlString(text string) string {
	if text != "" && !strings.ContainsAny(text, "\n\r\t\"'#") && !strings.Contains(text, ": ") &&
		!strings.ContainsAny(text[:1], " -?:,[]{}&*!|>%@`") && !strings.HasSuffix(text, " ") && !strings.HasSuffix(text, ":") {
		if value, _ := plainScalar(text).(string); value == text {
			return text
		}
	}
	encoded, _ := json.Marshal(text)

	return string(encoded)
}
