package mcp

import (
	"reflect"
	"strings"
	"testing"
)

func TestFrontmatterReadsTheYAMLSkillsUse(t *testing.T) {
	got, err := parseFrontmatter("\uFEFF---\n" + `name: weather-report # the skill's name
description: >
  Writes a report,
  folded onto one line.

  With a paragraph.
instructions: |-
  Line one
    indented
  # not a comment
metadata:
  author: 'O''Brien'
  version: "1.0"
  escaped: "tab\there \u00e9"
tools: [current-weather, "get-forecast", 'a, b']
limits: {max: 3, unit: days}
steps:
  - first
  - 2
  - name: nested
    when: always
  -
    plain: block
flags:
- true
- ~
- 1.5e3
long: this plain scalar
  continues here
empty:
url: https://example.com/a#b
` + "---\nBody\n")
	if err != nil {
		t.Fatal(err)
	}

	want := map[string]any{
		"name":         "weather-report",
		"description":  "Writes a report, folded onto one line.\nWith a paragraph.\n",
		"instructions": "Line one\n  indented\n# not a comment",
		"metadata":     map[string]any{"author": "O'Brien", "version": "1.0", "escaped": "tab\there é"},
		"tools":        []any{"current-weather", "get-forecast", "a, b"},
		"limits":       map[string]any{"max": int64(3), "unit": "days"},
		"steps":        []any{"first", int64(2), map[string]any{"name": "nested", "when": "always"}, map[string]any{"plain": "block"}},
		"flags":        []any{true, nil, 1500.0},
		"long":         "this plain scalar continues here",
		"empty":        nil,
		"url":          "https://example.com/a#b",
	}
	for key, value := range want {
		if !reflect.DeepEqual(got[key], value) {
			t.Errorf("%s: got %#v, want %#v", key, got[key], value)
		}
	}
	if len(got) != len(want) {
		t.Errorf("got keys %v", got)
	}
}

func TestFrontmatterRefusesWhatItCantReadFaithfully(t *testing.T) {
	for name, source := range map[string]string{
		"no block":       "name: x\n",
		"unclosed":       "---\nname: x\n",
		"tab":            "---\n\tname: x\n---\n",
		"duplicate":      "---\nname: x\nname: y\n---\n",
		"anchor":         "---\nname: &a x\n---\n",
		"alias":          "---\nname: *a\n---\n",
		"unclosed quote": "---\nname: \"x\n---\n",
		"bad escape":     "---\nname: \"\\q\"\n---\n",
		"not a mapping":  "---\n- a\n- b\n---\n",
		"not key value":  "---\njust text\n---\n",
		"over-indented":  "---\nname: x\n  other: y\n---\n",
		"unclosed flow":  "---\ntools: [a, b\n---\n",
		"trailing text":  "---\nname: \"x\" y\n---\n",
	} {
		if got, err := parseFrontmatter(source); err == nil {
			t.Errorf("%s: parsed as %#v", name, got)
		}
	}
}

func TestStringsAreWrittenAsYAMLThatReadsBack(t *testing.T) {
	for _, text := range []string{"plain words", "Converts: units", "- dash", "true", "123", "", " padded ", "quote's \"here\"", "line\nbreak", "ends with:", "# hash", "é and ü"} {
		written := yamlString(text)
		got, err := parseYAML("key: " + written)
		if err != nil || got["key"] != text {
			t.Errorf("%q wrote %s and read back %#v, %v", text, written, got["key"], err)
		}
	}
	if yamlString("plain words") != "plain words" {
		t.Error("plain text was quoted")
	}
}

func TestSkillFrontmatterFieldsAreChecked(t *testing.T) {
	for name, frontmatter := range map[string]map[string]any{
		"no name":        {"description": "x"},
		"capitals":       {"name": "Weather", "description": "x"},
		"double hyphen":  {"name": "a--b", "description": "x"},
		"long name":      {"name": strings.Repeat("a", 65), "description": "x"},
		"no description": {"name": "a"},
		"long desc":      {"name": "a", "description": strings.Repeat("a", 1025)},
		"compatibility":  {"name": "a", "description": "x", "compatibility": int64(1)},
		"metadata":       {"name": "a", "description": "x", "metadata": map[string]any{"version": 1.0}},
		"metadata list":  {"name": "a", "description": "x", "metadata": []any{"a"}},
	} {
		if checkFrontmatter(frontmatter) == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if err := checkFrontmatter(map[string]any{"name": "météo-2", "description": "x", "metadata": map[string]any{"a": "b"}}); err != nil {
		t.Error(err)
	}
}

func TestSkillURIsEncodeLikeRawurlencode(t *testing.T) {
	equal := func(got, want string) {
		t.Helper()
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	equal(rawURLEncode("a b+c/~é"), "a%20b%2Bc%2F~%C3%A9")
	decoded, err := urlDecode("a%20b%2Bc+")
	equal(decoded, "a b+c+")
	if err != nil {
		t.Error(err)
	}
	if _, err := urlDecode("bad%2"); err == nil {
		t.Error("a short escape decoded")
	}
	equal(skillMimeType("notes.MD"), "text/markdown")
	equal(skillMimeType("blob.unknown-extension"), "application/octet-stream")
}
