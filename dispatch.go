package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/web"
)

// cacheable are the methods whose results carry cache hints.
var cacheable = []string{
	"server/discover",
	"tools/list",
	"prompts/list",
	"resources/list",
	"resources/templates/list",
	"resources/read",
	"skills/list",
	"skills/get",
}

// CacheableMethods are the methods whose results carry cache hints, which
// clients may use to cache them.
func CacheableMethods() []string {
	return slices.Clone(cacheable)
}

// call is what a transport knows about a request besides its message.
type call struct {
	http   *web.Request
	notify func(message) error
}

// Serve answers one JSON-RPC message, as a transport reads it: the response
// to send, or nil for a notification. notify receives each notification the
// call sends, such as progress; it may be nil. ctx must carry the
// application, as a request's and a command's do.
//
// Streamable HTTP and stdio serve through it, and so may custom transports.
func (s *Server) Serve(ctx context.Context, raw []byte, notify func(notification []byte) error) []byte {
	c := call{}
	if notify != nil {
		c.notify = func(m message) error { return notify(encode(m)) }
	}

	if answer := s.serve(ctx, raw, c); answer != nil {
		return encode(answer)
	}

	return nil
}

func (s *Server) serve(ctx context.Context, raw []byte, c call) message {
	value := jsontext.Value(raw)
	if !value.IsValid() {
		return parseError.response(nil)
	}
	in, id, err := parseIncoming(value)
	if err != nil {
		return err.response(id)
	}

	return s.handle(ctx, in, c)
}

// handle answers one message, or returns nil for a notification.
func (s *Server) handle(ctx context.Context, in incoming, c call) message {
	if in.id == nil {
		return nil
	}
	if in.modern() {
		if err := in.checkModern(); err != nil {
			return err.response(in.id)
		}
	}

	result, err := s.answer(ctx, in, c)
	if err != nil {
		return err.response(in.id)
	}

	return resultMessage(in.id, s.finish(ctx, in, result))
}

// finish adds what every result carries: its type, the server's identity,
// and cache hints.
func (s *Server) finish(ctx context.Context, in incoming, result message) message {
	finished := message{"resultType": "complete"}

	_, retriedInput := in.params["inputResponses"]
	_, retriedState := in.params["requestState"]
	if slices.Contains(cacheable, in.method) && !retriedInput && !retriedState {
		cache, ok := s.CacheMethods[in.method]
		if !ok {
			cache = s.Cache
		}
		cache.addTo(finished)
	}
	maps.Copy(finished, result)

	meta, _ := finished["_meta"].(map[string]any)
	finished["_meta"] = withEntry(meta, metaServerInfo, s.implementation(ctx))

	return finished
}

func (s *Server) answer(ctx context.Context, in incoming, c call) (message, *RPCError) {
	switch in.method {
	case "initialize", "ping":
		// The stateless protocol has neither: clients discover the server,
		// and every request shows that it's alive.
		if in.modern() {
			break
		}
		if in.method == "ping" {
			return message{}, nil
		}
		return s.initialize(ctx, in.params), nil
	case "server/discover":
		return s.discover(), nil
	case "tools/list":
		return s.listTools(ctx, in, c)
	case "tools/call":
		return s.callTool(ctx, in, c)
	case "resources/list":
		return s.listResources(ctx, in, c, false)
	case "resources/templates/list":
		return s.listResources(ctx, in, c, true)
	case "resources/read":
		return s.readResource(ctx, in, c)
	case "prompts/list":
		return s.listPrompts(ctx, in, c)
	case "prompts/get":
		return s.getPrompt(ctx, in, c)
	case "completion/complete":
		if !s.completes() {
			return nil, &RPCError{Code: CodeMethodNotFound, Message: "Server does not support completions capability."}
		}
		return s.complete(ctx, in, c)
	case "skills/list", "skills/get":
		if len(s.Skills) == 0 {
			break
		}
		if in.method == "skills/list" {
			return s.listSkills(ctx, in, c)
		}
		return s.getSkill(ctx, in, c)
	case "subscriptions/listen":
		return s.listen(in, c), nil
	}

	return nil, &RPCError{Code: CodeMethodNotFound, Message: fmt.Sprintf("The method [%s] was not found.", in.method)}
}

func (s *Server) initialize(ctx context.Context, params map[string]any) message {
	version, _ := params["protocolVersion"].(string)
	if !slices.Contains(LegacyProtocolVersions, version) {
		version = LegacyProtocolVersions[0]
	}

	result := message{"protocolVersion": version, "capabilities": s.capabilities(), "serverInfo": s.implementation(ctx)}
	if s.Instructions != "" {
		result["instructions"] = s.Instructions
	}

	return result
}

func (s *Server) discover() message {
	result := message{"supportedVersions": ModernProtocolVersions, "capabilities": s.capabilities()}
	if s.Instructions != "" {
		result["instructions"] = s.Instructions
	}

	return result
}

// request is the request a tool, resource, or prompt sees.
func (s *Server) request(ctx context.Context, in incoming, c call, arguments map[string]any) *Request {
	r := NewRequest(ctx, arguments)
	if meta := in.meta(); meta != nil {
		r.meta = meta
	}
	r.http, r.notify, r.server = c.http, c.notify, s

	return r
}

func (s *Server) listTools(ctx context.Context, in incoming, c call) (message, *RPCError) {
	r := s.request(ctx, in, c, nil)
	var tools []message
	for _, tool := range s.Tools {
		if offered(tool, r) {
			tools = append(tools, toolDefinition(ctx, tool))
		}
	}

	return s.paginate(in, "tools", tools)
}

func (s *Server) callTool(ctx context.Context, in incoming, c call) (message, *RPCError) {
	name, err := requiredString(in.params, "name")
	if err != nil {
		return nil, err
	}
	arguments, err := argumentsOf(in.params)
	if err != nil {
		return nil, err
	}
	r := s.request(ctx, in, c, arguments)

	tool, found := s.tool(name)
	if !found || !offered(tool, r) {
		return nil, invalidParams("Tool [%s] not found.", name)
	}

	return toolResult(ctx, s.invoke(tool, r), true), nil
}

// invoke authorizes a call of tool and runs it, turning an error into a
// tool error the model sees.
func (s *Server) invoke(tool Tool, r *Request) *Response {
	if s.AuthorizeTool != nil {
		if err := s.AuthorizeTool(r, toolInfo(tool)); err != nil {
			return Error(toolErrorMessage(r, err))
		}
	}

	if s.ValidateInput {
		schema, _ := plainJSON(toolSchema(tool).inputSchema()).(map[string]any)
		if problems := checkArguments(schema, r.arguments); len(problems) > 0 {
			return Error(strings.Join(problems, " "))
		}
	}

	res, err := run(tool.Handle, r)
	if err != nil {
		res = Error(toolErrorMessage(r, err))
	}

	return res
}

func (s *Server) listResources(ctx context.Context, in incoming, c call, templates bool) (message, *RPCError) {
	r := s.request(ctx, in, c, nil)
	var resources []message
	for _, resource := range s.Resources {
		_, templated := resourceTemplate(resource)
		if templated == templates && offered(resource, r) {
			resources = append(resources, resourceDefinition(ctx, resource))
		}
	}

	key := "resources"
	if templates {
		key = "resourceTemplates"
	} else {
		for _, skill := range s.skills(ctx, r) {
			resources = append(resources, skill.resourceDefinition("SKILL.md"))
		}
	}

	return s.paginate(in, key, resources)
}

func (s *Server) readResource(ctx context.Context, in incoming, c call) (message, *RPCError) {
	uri, err := requiredString(in.params, "uri")
	if err != nil {
		return nil, err
	}
	r := s.request(ctx, in, c, nil)
	r.uri = uri

	resource, variables, found := s.resourceAt(uri, r)
	if !found {
		if skill, file, ok := s.skillFileAt(ctx, uri, r); ok {
			return readSkillFile(skill, file, uri)
		}
		return nil, &RPCError{Code: CodeInvalidParams, Message: fmt.Sprintf("Resource [%s] not found.", uri), Data: message{"uri": uri}}
	}
	for name, value := range variables {
		r.arguments[name] = value
	}
	app, isApp := appMeta(resource)
	r.app = app

	res, handleErr := run(resource.Handle, r)
	if handleErr != nil {
		return nil, rpcError(ctx, handleErr)
	}
	if res.isError {
		return nil, internalError(res.Text())
	}

	mimeType := resourceMimeType(resource)
	contents := make([]message, len(res.content))
	for i, content := range res.content {
		// A resource's contents are the resource: one embedded in them, as
		// tools and prompts may answer with, is a mistake upstream refuses.
		if content.kind == embeddedContent {
			return nil, rpcError(ctx, fmt.Errorf("mcp: resource [%s] answered with an embedded resource, which only tools and prompts may return", uri))
		}
		contents[i] = content.resourceContents(uri, mimeType)
		if isApp {
			meta, _ := contents[i]["_meta"].(map[string]any)
			contents[i]["_meta"] = withEntry(meta, "ui", app.message(ctx))
		}
	}

	result := message{"contents": contents}
	if cache, ok := resourceCache(resource); ok {
		cache.addTo(result)
	}
	if len(res.meta) > 0 {
		result["_meta"] = res.meta
	}

	return result, nil
}

// resourceAt finds the resource that answers uri, preferring one at exactly
// that URI over a template that matches it.
func (s *Server) resourceAt(uri string, r *Request) (Resource, map[string]string, bool) {
	for _, resource := range s.Resources {
		if _, templated := resourceTemplate(resource); !templated && resourceURI(resource) == uri && offered(resource, r) {
			return resource, nil, true
		}
	}
	for _, resource := range s.Resources {
		template, templated := resourceTemplate(resource)
		if !templated {
			continue
		}
		if variables, ok := template.Match(uri); ok && offered(resource, r) {
			return resource, variables, true
		}
	}

	return nil, nil, false
}

func (s *Server) listPrompts(ctx context.Context, in incoming, c call) (message, *RPCError) {
	r := s.request(ctx, in, c, nil)
	var prompts []message
	for _, prompt := range s.Prompts {
		if offered(prompt, r) {
			prompts = append(prompts, promptDefinition(ctx, prompt))
		}
	}

	return s.paginate(in, "prompts", prompts)
}

func (s *Server) prompt(name string, r *Request) (Prompt, bool) {
	for _, prompt := range s.Prompts {
		if PromptName(prompt) == name && offered(prompt, r) {
			return prompt, true
		}
	}

	return nil, false
}

func (s *Server) getPrompt(ctx context.Context, in incoming, c call) (message, *RPCError) {
	name, err := requiredString(in.params, "name")
	if err != nil {
		return nil, err
	}
	arguments, err := argumentsOf(in.params)
	if err != nil {
		return nil, err
	}
	r := s.request(ctx, in, c, arguments)

	prompt, found := s.prompt(name, r)
	if !found {
		return nil, invalidParams("Prompt [%s] not found.", name)
	}

	res, handleErr := run(prompt.Handle, r)
	if handleErr != nil {
		return nil, rpcError(ctx, handleErr)
	}
	if res.isError {
		return nil, internalError(res.Text())
	}

	messages := make([]message, len(res.content))
	for i, content := range res.content {
		messages[i] = message{"role": content.Role(), "content": content.block(ctx)}
	}

	result := message{"description": prompt.Description(), "messages": messages}
	if len(res.meta) > 0 {
		result["_meta"] = res.meta
	}

	return result, nil
}

func (s *Server) complete(ctx context.Context, in incoming, c call) (message, *RPCError) {
	ref, hasRef := in.params["ref"].(map[string]any)
	argument, hasArgument := in.params["argument"].(map[string]any)
	if !hasRef || !hasArgument {
		return nil, invalidParams("Missing required parameters: ref and argument")
	}
	name, _ := argument["name"].(string)
	value, _ := argument["value"].(string)
	filled := map[string]string{}
	if given, ok := in.params["context"].(map[string]any); ok {
		arguments, _ := given["arguments"].(map[string]any)
		for key, value := range arguments {
			if text, ok := value.(string); ok {
				filled[key] = text
			}
		}
	}
	r := s.request(ctx, in, c, nil)

	var values []string
	switch kind, _ := ref["type"].(string); kind {
	case "ref/prompt":
		promptName, _ := ref["name"].(string)
		prompt, found := s.prompt(promptName, r)
		if !found {
			return nil, invalidParams("Prompt [%s] not found.", promptName)
		}
		values = complete(prompt, name, value, filled)
	case "ref/resource":
		uri, _ := ref["uri"].(string)
		resource, found := s.completedResource(uri, r)
		if !found {
			return nil, invalidParams("Resource [%s] not found.", uri)
		}
		values = complete(resource, name, value, filled)
	default:
		return nil, invalidParams("The [ref] must be a ref/prompt or a ref/resource.")
	}

	total := len(values)
	values = values[:min(total, 100)]
	if values == nil {
		values = []string{}
	}

	return message{"completion": message{"values": values, "total": total, "hasMore": total > 100}}, nil
}

// completedResource finds the resource a completion names by its URI, or by
// its URI template as written.
func (s *Server) completedResource(uri string, r *Request) (Resource, bool) {
	for _, resource := range s.Resources {
		template, templated := resourceTemplate(resource)
		matches := templated && template.String() == uri || !templated && resourceURI(resource) == uri
		if matches && offered(resource, r) {
			return resource, true
		}
	}

	return nil, false
}

// listen acknowledges a subscription. The server's lists never change, so it
// agrees to no notifications and ends the subscription straight away.
func (s *Server) listen(in incoming, c call) message {
	if c.notify != nil {
		_ = c.notify(notificationMessage("notifications/subscriptions/acknowledged", message{
			"_meta":         message{metaSubscriptionID: in.id},
			"notifications": message{},
		}))
	}

	return message{"_meta": message{metaSubscriptionID: in.id}}
}

// paginate is one page of a listing, from the request's cursor and the
// page size it asks for with per_page, up to the server's MaxPageSize.
func (s *Server) paginate(in incoming, key string, items []message) (message, *RPCError) {
	offset := 0
	if cursor, ok := in.params["cursor"].(string); ok {
		decoded, valid := decodeCursor(cursor)
		if !valid {
			return nil, invalidParams("Invalid params: the [cursor] is invalid.")
		}
		offset = decoded
	} else if cursor, present := in.params["cursor"]; present && cursor != nil {
		return nil, invalidParams("Invalid params: the [cursor] must be a string.")
	}
	size, err := s.perPage(in.params["per_page"])
	if err != nil {
		return nil, err
	}

	result := message{}
	if offset+size < len(items) {
		result["nextCursor"] = encodeCursor(offset + size)
	}
	page := items[min(offset, len(items)):min(offset+size, len(items))]
	if page == nil {
		page = []message{}
	}
	result[key] = page

	return result, nil
}

// perPage is the page size a listing asks for, or the server's.
func (s *Server) perPage(requested any) (int, *RPCError) {
	if requested == nil {
		return min(s.pageSize(), s.maxPageSize()), nil
	}
	number, ok := requested.(float64)
	if !ok || number != float64(int(number)) || number < 1 {
		return 0, invalidParams("Invalid params: the [per_page] must be an integer of at least 1.")
	}

	return min(int(number), s.maxPageSize()), nil
}

func encodeCursor(offset int) string {
	return base64.RawURLEncoding.EncodeToString(encode(message{"offset": offset}))
}

func decodeCursor(cursor string) (int, bool) {
	decoded, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return 0, false
	}
	var position struct {
		Offset *int `json:"offset"`
	}
	if json.Unmarshal(decoded, &position) != nil || position.Offset == nil || *position.Offset < 0 {
		return 0, false
	}

	return *position.Offset, true
}

func requiredString(params map[string]any, key string) (string, *RPCError) {
	value, _ := params[key].(string)
	if value == "" {
		return "", invalidParams("Missing [%s] parameter.", key)
	}

	return value, nil
}

func argumentsOf(params map[string]any) (map[string]any, *RPCError) {
	switch arguments := params["arguments"].(type) {
	case nil:
		return map[string]any{}, nil
	case map[string]any:
		return arguments, nil
	}

	return nil, invalidParams("Invalid params: the [arguments] member must be an object.")
}

// run calls a primitive's Handle, turning a panic into an error, since the
// call may run apart from the request's own recovery.
func run(handle func(r *Request) (*Response, error), r *Request) (res *Response, err error) {
	defer func() {
		if value := recover(); value != nil {
			res, err = nil, fmt.Errorf("mcp: panic: %v", value)
		}
	}()

	res, err = handle(r)
	if err == nil && res == nil {
		res = Many()
	}

	return res, err
}

// toolResult is a tool response as a tools/call result. Without mirror, it
// leaves out the text that only repeats the structured content.
func toolResult(ctx context.Context, res *Response, mirror bool) message {
	content := []message{}
	for _, piece := range res.content {
		if piece.kind != blobContent && (mirror || !piece.mirrorsStructured) {
			content = append(content, piece.block(ctx))
		}
	}

	result := message{"content": content, "isError": res.isError}
	if res.structured != nil {
		result["structuredContent"] = res.structured
	}
	if len(res.meta) > 0 {
		result["_meta"] = res.meta
	}

	return result
}

// validationMessages are the messages of a validation failure, if err is
// one.
func validationMessages(err error) (string, bool) {
	invalid, ok := errors.AsType[*web.InputError](err)
	if !ok {
		return "", false
	}

	var messages []string
	for _, field := range invalid.Fields {
		messages = append(messages, field.Messages...)
	}

	return strings.Join(messages, " "), true
}

func clientError(err error) bool {
	status := web.StatusOf(err)

	return status >= 400 && status < 500
}

// toolErrorMessage is what the model sees when a tool fails.
func toolErrorMessage(ctx context.Context, err error) string {
	if messages, ok := validationMessages(err); ok {
		return messages
	}
	if clientError(err) || config.From(ctx).App.Debug {
		return err.Error()
	}

	laravel.Report(ctx, err)

	return "An internal server error occurred."
}

// rpcError is a resource's or prompt's failure as a JSON-RPC error.
func rpcError(ctx context.Context, err error) *RPCError {
	if messages, ok := validationMessages(err); ok {
		return invalidParams("%s", messages)
	}
	if clientError(err) {
		return invalidParams("%s", err.Error())
	}
	if config.From(ctx).App.Debug {
		return internalError(err.Error())
	}

	laravel.Report(ctx, err)

	return internalError("Something went wrong while processing the request.")
}
