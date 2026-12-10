package mcptest

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"go.laravel.com/auth"

	mcp "github.com/reusserdesign/laravel-go-mcp"
)

// Completion asks the server to complete an argument of a prompt or
// resource template, as a client does while the user types: ref is one of
// the server's prompts or resources, or a prompt's name or a resource's URI
// or URI template, and context holds the arguments already filled in.
func (c *Client) Completion(ref any, argument, value string, context map[string]string) *Response {
	c.t.Helper()

	var reference map[string]any
	switch ref := ref.(type) {
	case string:
		if strings.Contains(ref, "://") {
			reference = map[string]any{"type": "ref/resource", "uri": ref}
		} else {
			reference = map[string]any{"type": "ref/prompt", "name": ref}
		}
	default:
		// Prompts and resources have the same methods, so the server's
		// lists say which ref is.
		for _, resource := range c.server.Resources {
			if reflect.DeepEqual(resource, ref) {
				reference = map[string]any{"type": "ref/resource", "uri": mcp.ResourceURI(resource)}
			}
		}
		for _, prompt := range c.server.Prompts {
			if reflect.DeepEqual(prompt, ref) {
				reference = map[string]any{"type": "ref/prompt", "name": mcp.PromptName(prompt)}
			}
		}
		if reference == nil {
			c.t.Fatalf("mcptest: the server has no prompt or resource %T to complete", ref)
		}
	}

	params := map[string]any{"ref": reference, "argument": map[string]any{"name": argument, "value": value}}
	if len(context) > 0 {
		params["context"] = map[string]any{"arguments": context}
	}

	return c.Request("completion/complete", params)
}

// Instructions are the instructions the server gives clients.
func (c *Client) Instructions() string {
	c.t.Helper()

	instructions, _ := c.Request("server/discover", nil).Result()["instructions"].(string)

	return instructions
}

// Capabilities are the capabilities the server advertises.
func (c *Client) Capabilities() map[string]any {
	c.t.Helper()

	capabilities, _ := c.Request("server/discover", nil).Result()["capabilities"].(map[string]any)

	return capabilities
}

// ServerInfo is the server's name, version, and other details, as every
// result's _meta carries them.
func (c *Client) ServerInfo() map[string]any {
	c.t.Helper()

	meta, _ := c.Request("server/discover", nil).Result()["_meta"].(map[string]any)
	info, _ := meta["io.modelcontextprotocol/serverInfo"].(map[string]any)

	return info
}

// CompletionValues are the values a completion suggested.
func (r *Response) CompletionValues() []string {
	completion, _ := r.Result()["completion"].(map[string]any)
	values, _ := completion["values"].([]any)
	suggested := []string{}
	for _, value := range values {
		if text, ok := value.(string); ok {
			suggested = append(suggested, text)
		}
	}

	return suggested
}

// AssertHasCompletions asserts that the response is a completion that
// suggests each of values, among others.
func (r *Response) AssertHasCompletions(values ...string) *Response {
	r.t.Helper()

	if _, ok := r.Result()["completion"].(map[string]any); !ok {
		r.t.Errorf("no completion data found in the response: %v", r.message)
		return r
	}
	suggested := r.CompletionValues()
	for _, value := range values {
		if !slices.Contains(suggested, value) {
			r.t.Errorf("expected the completion value %q, got %v", value, suggested)
		}
	}

	return r
}

// AssertCompletionValues asserts the values a completion suggested, in
// order.
func (r *Response) AssertCompletionValues(values ...string) *Response {
	r.t.Helper()

	if suggested := r.CompletionValues(); !slices.Equal(suggested, values) {
		r.t.Errorf("the completion values are %v, want %v", suggested, values)
	}

	return r
}

// AssertCompletionCount asserts how many values a completion suggested.
func (r *Response) AssertCompletionCount(count int) *Response {
	r.t.Helper()

	if suggested := r.CompletionValues(); len(suggested) != count {
		r.t.Errorf("expected %d completions, got %d: %v", count, len(suggested), suggested)
	}

	return r
}

// AssertHasNoErrors asserts that the call succeeded, as [Response.AssertOK]
// does.
func (r *Response) AssertHasNoErrors() *Response {
	r.t.Helper()

	return r.AssertOK()
}

// AssertAuthenticated asserts that the call ran as a signed-in user.
func (r *Response) AssertAuthenticated() *Response {
	r.t.Helper()

	if auth.ID(r.ctx) == "" {
		r.t.Error("the user is not authenticated")
	}

	return r
}

// AssertGuest asserts that the call ran without a signed-in user.
func (r *Response) AssertGuest() *Response {
	r.t.Helper()

	if auth.ID(r.ctx) != "" {
		r.t.Error("the user is authenticated")
	}

	return r
}

// AssertAuthenticatedAs asserts that the call ran as user.
func (r *Response) AssertAuthenticatedAs[U auth.Authenticatable](user *U) *Response {
	r.t.Helper()

	actual := auth.ID(r.ctx)
	switch expected := auth.ID(auth.WithUser(context.Background(), user)); {
	case actual == "":
		r.t.Error("the current user is not authenticated")
	case actual != expected || auth.User[U](r.ctx) == nil:
		r.t.Errorf("the call ran as user %s, not %s", actual, expected)
	}

	return r
}

// Progress is the progress the call reported, in order.
func (r *Response) Progress() []map[string]any {
	var progress []map[string]any
	for _, notification := range r.notifications {
		if notification["method"] == "notifications/progress" {
			params, _ := notification["params"].(map[string]any)
			progress = append(progress, params)
		}
	}

	return progress
}

// AssertProgressCount asserts how many progress notifications the call
// sent.
func (r *Response) AssertProgressCount(count int) *Response {
	r.t.Helper()

	if progress := r.Progress(); len(progress) != count {
		r.t.Errorf("the call reported progress %d times, want %d: %v", len(progress), count, progress)
	}

	return r
}

// AssertStructuredContentPaths asserts the value at each "dot" path of the
// structured content.
func (r *Response) AssertStructuredContentPaths(paths map[string]any) *Response {
	r.t.Helper()

	for _, path := range sortedKeys(paths) {
		r.AssertStructuredContentPath(path, paths[path])
	}

	return r
}

// AssertStructuredContentPathCanonicalizing asserts that the array at path
// holds the expected items, in any order.
func (r *Response) AssertStructuredContentPathCanonicalizing(path string, expected []any) *Response {
	r.t.Helper()

	actual, _ := at(r.StructuredContent(), path)
	if !reflect.DeepEqual(canonical(actual), canonical(plain(expected))) {
		r.t.Errorf("the structured content at %q is %v, want %v in any order", path, actual, plain(expected))
	}

	return r
}

// AssertStructuredContentPathsCanonicalizing asserts each path's array, in
// any order.
func (r *Response) AssertStructuredContentPathsCanonicalizing(paths map[string][]any) *Response {
	r.t.Helper()

	for _, path := range sortedKeys(paths) {
		r.AssertStructuredContentPathCanonicalizing(path, paths[path])
	}

	return r
}

// AssertSimilarStructuredContent asserts that the structured content equals
// expected, with arrays in any order.
func (r *Response) AssertSimilarStructuredContent(expected any) *Response {
	r.t.Helper()

	if actual := r.StructuredContent(); !reflect.DeepEqual(canonical(actual), canonical(plain(expected))) {
		r.t.Errorf("the structured content %v isn't similar to %v", actual, plain(expected))
	}

	return r
}

// AssertStructuredContentFragment asserts that each key and value of
// fragment appears in an object somewhere in the structured content.
func (r *Response) AssertStructuredContentFragment(fragment map[string]any) *Response {
	r.t.Helper()

	expected := plain(fragment).(map[string]any)
	for _, key := range sortedKeys(expected) {
		if !hasPair(r.StructuredContent(), key, expected[key]) {
			r.t.Errorf("the structured content %v has no %q: %v", r.StructuredContent(), key, expected[key])
		}
	}

	return r
}

// AssertStructuredContentFragments asserts each fragment.
func (r *Response) AssertStructuredContentFragments(fragments ...map[string]any) *Response {
	r.t.Helper()

	for _, fragment := range fragments {
		r.AssertStructuredContentFragment(fragment)
	}

	return r
}

// AssertStructuredContentMissing asserts that the structured content lacks
// at least one key and value of fragment, as Laravel's assertJsonMissing
// does.
func (r *Response) AssertStructuredContentMissing(fragment map[string]any) *Response {
	r.t.Helper()

	expected := plain(fragment).(map[string]any)
	for key, value := range expected {
		if !hasPair(r.StructuredContent(), key, value) {
			return r
		}
	}
	r.t.Errorf("the structured content %v contains %v", r.StructuredContent(), expected)

	return r
}

// AssertStructuredContentMissingExact asserts that no object in the
// structured content holds every key and value of fragment.
func (r *Response) AssertStructuredContentMissingExact(fragment map[string]any) *Response {
	r.t.Helper()

	if hasFragment(r.StructuredContent(), plain(fragment).(map[string]any)) {
		r.t.Errorf("the structured content %v contains exactly %v", r.StructuredContent(), plain(fragment))
	}

	return r
}

// AssertStructuredContentMissingPaths asserts that none of the "dot" paths
// exist.
func (r *Response) AssertStructuredContentMissingPaths(paths ...string) *Response {
	r.t.Helper()

	for _, path := range paths {
		r.AssertStructuredContentMissingPath(path)
	}

	return r
}

// AssertStructuredContentStructure asserts that the structured content has
// the keys structure names, as Laravel's assertJsonStructure does: a list
// of keys, a map from a key to the structure under it, and "*" for every
// item of an array or value of an object.
//
//	res.AssertStructuredContentStructure([]any{"location", map[string]any{"days": map[string]any{"*": []any{"day", "high"}}}})
func (r *Response) AssertStructuredContentStructure(structure any) *Response {
	r.t.Helper()

	if problem := matchStructure(r.StructuredContent(), structure, false, ""); problem != "" {
		r.t.Errorf("the structured content doesn't have the structure: %s", problem)
	}

	return r
}

// AssertExactStructuredContentStructure asserts the structure, with no keys
// besides those it names.
func (r *Response) AssertExactStructuredContentStructure(structure any) *Response {
	r.t.Helper()

	if problem := matchStructure(r.StructuredContent(), structure, true, ""); problem != "" {
		r.t.Errorf("the structured content doesn't have exactly the structure: %s", problem)
	}

	return r
}

// AssertStructuredContentIsArray asserts that the structured content at a
// "dot" path, or at its root for "", is a JSON array.
func (r *Response) AssertStructuredContentIsArray(path string) *Response {
	r.t.Helper()

	if value, _ := at(r.StructuredContent(), path); reflect.TypeOf(value) != reflect.TypeFor[[]any]() {
		r.t.Errorf("the structured content at %q is not an array: %v", path, value)
	}

	return r
}

// AssertStructuredContentIsObject asserts that the structured content at a
// "dot" path, or at its root for "", is a JSON object.
func (r *Response) AssertStructuredContentIsObject(path string) *Response {
	r.t.Helper()

	if value, _ := at(r.StructuredContent(), path); reflect.TypeOf(value) != reflect.TypeFor[map[string]any]() {
		r.t.Errorf("the structured content at %q is not an object: %v", path, value)
	}

	return r
}

// Dump logs the whole JSON-RPC response and its notifications.
func (r *Response) Dump() *Response {
	r.t.Helper()

	encoded, _ := json.Marshal(map[string]any{"response": r.message, "notifications": r.notifications})
	r.t.Log(string(encoded))

	return r
}

// Dump logs the listing.
func (l *List) Dump() *List {
	l.t.Helper()

	encoded, _ := json.Marshal(l.items)
	l.t.Log(string(encoded))

	return l
}

// canonical is value with every array sorted, so values compare regardless
// of order.
func canonical(value any) any {
	switch value := value.(type) {
	case []any:
		items := make([]any, len(value))
		for i, item := range value {
			items[i] = canonical(item)
		}
		slices.SortFunc(items, func(a, b any) int {
			left, _ := json.Marshal(a, json.Deterministic(true))
			right, _ := json.Marshal(b, json.Deterministic(true))
			return cmp.Compare(string(left), string(right))
		})
		return items
	case map[string]any:
		fields := map[string]any{}
		for key, item := range value {
			fields[key] = canonical(item)
		}
		return fields
	}

	return value
}

// hasPair reports whether an object anywhere in value has key with
// expected.
func hasPair(value any, key string, expected any) bool {
	switch value := value.(type) {
	case map[string]any:
		if actual, ok := value[key]; ok && contains(actual, expected) && contains(expected, actual) {
			return true
		}
		for _, item := range value {
			if hasPair(item, key, expected) {
				return true
			}
		}
	case []any:
		for _, item := range value {
			if hasPair(item, key, expected) {
				return true
			}
		}
	}

	return false
}

// hasFragment reports whether an object anywhere in value has every key of
// fragment with its value.
func hasFragment(value any, fragment map[string]any) bool {
	switch value := value.(type) {
	case map[string]any:
		all := true
		for key, expected := range fragment {
			if actual, ok := value[key]; !ok || !reflect.DeepEqual(actual, expected) {
				all = false
				break
			}
		}
		if all {
			return true
		}
		for _, item := range value {
			if hasFragment(item, fragment) {
				return true
			}
		}
	case []any:
		for _, item := range value {
			if hasFragment(item, fragment) {
				return true
			}
		}
	}

	return false
}

// matchStructure describes how value differs from structure, or is "".
func matchStructure(value, structure any, exact bool, at string) string {
	keys := map[string]any{}
	switch structure := structure.(type) {
	case nil:
		return ""
	case []string:
		for _, key := range structure {
			keys[key] = nil
		}
	case []any:
		for _, item := range structure {
			switch item := item.(type) {
			case string:
				keys[item] = nil
			case map[string]any:
				for key, nested := range item {
					keys[key] = nested
				}
			default:
				return fmt.Sprintf("the structure at %q names %v, not a key", at, item)
			}
		}
	case map[string]any:
		keys = structure
	default:
		return fmt.Sprintf("the structure at %q is %T, not a list or map of keys", at, structure)
	}

	if nested, ok := keys["*"]; ok {
		var items []any
		switch value := value.(type) {
		case []any:
			items = value
		case map[string]any:
			for _, key := range sortedKeys(value) {
				items = append(items, value[key])
			}
		default:
			return fmt.Sprintf("%q is not an array or object", at)
		}
		for i, item := range items {
			if problem := matchStructure(item, nested, exact, fmt.Sprintf("%s.%d", at, i)); problem != "" {
				return problem
			}
		}
		return ""
	}

	fields, ok := value.(map[string]any)
	if !ok {
		return fmt.Sprintf("%q is not an object", at)
	}
	for _, key := range sortedKeys(keys) {
		actual, present := fields[key]
		if !present {
			return fmt.Sprintf("%q is missing", joinPath(at, key))
		}
		if problem := matchStructure(actual, keys[key], exact, joinPath(at, key)); problem != "" {
			return problem
		}
	}
	if exact {
		for _, key := range sortedKeys(fields) {
			if _, named := keys[key]; !named {
				return fmt.Sprintf("%q isn't in the structure", joinPath(at, key))
			}
		}
	}

	return ""
}

func joinPath(at, key string) string {
	if at == "" {
		return key
	}

	return at + "." + key
}

func sortedKeys[V any](entries map[string]V) []string {
	keys := make([]string, 0, len(entries))
	for key := range entries {
		keys = append(keys, key)
	}
	slices.Sort(keys)

	return keys
}
