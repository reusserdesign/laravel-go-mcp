package mcp

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"go/format"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/console"
	"go.laravel.com/str"
)

// makeName matches the names make:mcp-* takes, such as CurrentWeather or
// current-weather.
var makeName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*(?:[_-][A-Za-z0-9]+)*$`)

// Make writes a new server, tool, resource, prompt, app resource, or skill
// under mcp/ in the application, as make:mcp-{kind}. Like laravel/mcp's
// generators, it refuses to overwrite a file unless --force is given.
type Make struct {
	kind  string
	force bool
}

// makeCommands are the make:mcp-* commands.
func makeCommands() []laravel.Command {
	var commands []laravel.Command
	for _, kind := range []string{"server", "tool", "resource", "prompt", "app-resource", "skill"} {
		commands = append(commands, &Make{kind: kind})
	}

	return commands
}

func (m *Make) Name() string { return "make:mcp-" + m.kind }

func (m *Make) Description() string {
	switch m.kind {
	case "app-resource":
		return "Create an MCP app resource and its view"
	case "skill":
		return "Create an MCP skill and its SKILL.md"
	}

	return "Create an MCP " + m.kind
}

func (m *Make) Arguments() []laravel.Argument {
	return []laravel.Argument{{Name: "NAME", Description: "The type's name, such as CurrentWeather or current-weather", Required: true}}
}

// Flags declares --force.
func (m *Make) Flags(flags *flag.FlagSet) {
	flags.BoolVar(&m.force, "force", false, "Overwrite files that already exist")
}

// makeNames are the names a stub is filled in with.
type makeNames struct {
	Type  string // CurrentWeather: the Go type or function.
	Kebab string // current-weather: the name clients see.
	Title string // Current Weather: a display name.
}

func (m *Make) Run(ctx context.Context, c *console.Console) error {
	names, err := namesFor(c.Args[0])
	if err != nil {
		return err
	}
	base := config.From(ctx).App.BasePath
	if m.kind == "skill" && len(skillNameFor(names)) > 64 {
		return fmt.Errorf("the skill name [%s] must not be longer than 64 characters", skillNameFor(names))
	}

	pkg := map[string]string{"app-resource": "resources", "server": "servers"}[m.kind]
	if pkg == "" {
		pkg = m.kind + "s"
	}
	source, err := format.Source([]byte(fill(stubs[m.kind], pkg, names)))
	if err != nil {
		return fmt.Errorf("mcp: the %s stub doesn't parse: %w", m.kind, err)
	}
	file := filepath.ToSlash(filepath.Join("mcp", pkg, str.Snake(names.Type)+".go"))
	if err := m.write(base, file, source, "MCP "+strings.ReplaceAll(m.kind, "-", " ")); err != nil {
		return err
	}
	c.Successf("MCP %s created at `%s`.", strings.ReplaceAll(m.kind, "-", " "), file)

	switch m.kind {
	case "server":
		handle := kebabName(names.Type, "Server")
		c.Infof("Serve it in `bootstrap/app.go` with mcp.New(mcp.Web(\"/mcp/%s\", servers.%s()), mcp.Local(\"%s\", servers.%s())).", handle, names.Type, handle, names.Type)
	case "app-resource":
		view := filepath.ToSlash(filepath.Join("resources", "views", "mcp", kebabName(names.Type, "Resource")+".html"))
		if err := m.write(base, view, []byte(appViewStub), "view"); err != nil {
			c.Warn(err.Error())
			break
		}
		c.Successf("View created at `%s`.", view)
	case "skill":
		skill := filepath.ToSlash(filepath.Join("resources", "skills", skillNameFor(names), "SKILL.md"))
		contents := strings.NewReplacer("{{name}}", skillNameFor(names), "{{Title}}", names.Title).Replace(skillStub)
		if err := m.write(base, skill, []byte(contents), "skill file"); err != nil {
			c.Warn(err.Error())
			break
		}
		c.Successf("Skill file created at `%s`.", skill)
	}

	return nil
}

// write creates file under base, refusing to replace one unless forced.
func (m *Make) write(base, file string, data []byte, what string) error {
	path := filepath.Join(base, filepath.FromSlash(file))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if m.force {
		return os.WriteFile(path, data, 0o644)
	}

	created, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("the %s `%s` already exists; pass --force to replace it", what, file)
	}
	if err != nil {
		return err
	}
	_, err = created.Write(data)

	return errors.Join(err, created.Close())
}

// namesFor is the names a stub needs for name, or why name can't be used.
func namesFor(name string) (makeNames, error) {
	name = strings.TrimSpace(name)
	if !makeName.MatchString(name) {
		return makeNames{}, fmt.Errorf("the name `%s` needs to start with a letter and have only letters, digits, dashes, and underscores", name)
	}
	typeName := name
	if strings.ContainsAny(name, "-_") {
		typeName = str.Studly(name)
	}
	typeName = strings.ToUpper(typeName[:1]) + typeName[1:]
	if strings.HasSuffix(str.Snake(typeName), "_test") {
		return makeNames{}, fmt.Errorf("the name `%s` can't end in `test`, since Go builds files ending in `_test.go` only for tests", name)
	}

	return makeNames{Type: typeName, Kebab: str.Kebab(typeName), Title: headline(typeName)}, nil
}

// skillNameFor is a skill's name: the type's words, lowercased, without a
// Skill suffix.
func skillNameFor(names makeNames) string {
	return kebabName(names.Type, "Skill")
}

func fill(stub, pkg string, names makeNames) string {
	return strings.NewReplacer(
		"{{package}}", pkg,
		"{{Type}}", names.Type,
		"{{kebab}}", names.Kebab,
		"{{Title}}", names.Title,
		"{{server}}", kebabName(names.Type, "Server"),
		"{{resource}}", kebabName(names.Type, "Resource"),
		"{{skill}}", skillNameFor(names),
	).Replace(stub)
}

var stubs = map[string]string{
	"server": `package {{package}}

import mcp "github.com/reusserdesign/laravel-go-mcp"

// {{Type}} is the {{Title}} MCP server. Serve it from bootstrap/app.go:
//
//	mcp.New(
//		mcp.Web("/mcp/{{server}}", servers.{{Type}}()),
//		mcp.Local("{{server}}", servers.{{Type}}()),
//	)
func {{Type}}() *mcp.Server {
	return &mcp.Server{
		Name:         "{{Title}}",
		Version:      "0.0.1",
		Instructions: "Instructions describing how to use the server and its features.",
		Tools:        []mcp.Tool{
			//
		},
		Resources: []mcp.Resource{
			//
		},
		Prompts: []mcp.Prompt{
			//
		},
	}
}
`,

	"tool": `package {{package}}

import (
	mcp "github.com/reusserdesign/laravel-go-mcp"
	"go.laravel.com/validation"
)

// {{Type}}Input is what the tool is called with. Each field is an argument:
// the json tag names it, the description tag tells the model what to send,
// and a field without omitempty or omitzero is required.
type {{Type}}Input struct {
	//
}

// Rules checks the input before Handle uses it. The model sees each
// message, so say what to send instead.
func (in *{{Type}}Input) Rules() validation.Rules {
	return validation.For(in)
}

// {{Type}} is a tool. Add it to a server's Tools.
type {{Type}} struct{}

// Description tells the model what the tool does and when to use it.
func ({{Type}}) Description() string {
	return "A description of what this tool does."
}

// Schema is the input schema, from {{Type}}Input's fields.
func ({{Type}}) Schema() mcp.Schema {
	return mcp.SchemaOf[{{Type}}Input]()
}

// Handle runs the tool.
func ({{Type}}) Handle(r *mcp.Request) (*mcp.Response, error) {
	input, err := r.Validate[{{Type}}Input]()
	if err != nil {
		return nil, err
	}
	_ = input

	return mcp.Text("The content generated by the tool."), nil
}
`,

	"resource": `package {{package}}

import mcp "github.com/reusserdesign/laravel-go-mcp"

// {{Type}} is a resource, read at file://resources/{{resource}} unless a URI
// method says otherwise. Add it to a server's Resources.
type {{Type}} struct{}

// Description says what the resource contains.
func ({{Type}}) Description() string {
	return "A description of what this resource contains."
}

// Handle reads the resource.
func ({{Type}}) Handle(r *mcp.Request) (*mcp.Response, error) {
	return mcp.Text("The resource content."), nil
}
`,

	"prompt": `package {{package}}

import mcp "github.com/reusserdesign/laravel-go-mcp"

// {{Type}} is a prompt. Add it to a server's Prompts.
type {{Type}} struct{}

// Description says what the prompt does.
func ({{Type}}) Description() string {
	return "A description of what this prompt does."
}

// Arguments are what the prompt is filled in with.
func ({{Type}}) Arguments() []mcp.Argument {
	return []mcp.Argument{
		//
	}
}

// Handle writes the prompt's messages.
func ({{Type}}) Handle(r *mcp.Request) (*mcp.Response, error) {
	return mcp.Text("The content generated by the prompt."), nil
}
`,

	"app-resource": `package {{package}}

import mcp "github.com/reusserdesign/laravel-go-mcp"

// {{Type}} is an MCP App: HTML that hosts render in a sandbox, read at
// ui://resources/{{resource}}. Its page is resources/views/mcp/{{resource}}.html.
// Add it to a server's Resources, and link tools to it with a RendersApp
// method.
type {{Type}} struct{}

// Description says what the app shows.
func ({{Type}}) Description() string {
	return "A description of what this app resource does."
}

// App is how hosts render the app: the origins it may reach, the browser
// permissions it needs, and the CDN libraries it loads.
func ({{Type}}) App() mcp.AppMeta {
	return mcp.AppMeta{}
}

// Handle renders the app's page.
func ({{Type}}) Handle(r *mcp.Request) (*mcp.Response, error) {
	return mcp.View(r, "mcp.{{resource}}", map[string]any{"Title": "{{Title}}"})
}
`,

	"skill": `package {{package}}

// {{Type}} is the {{skill}} skill. Its instructions are in
// resources/skills/{{skill}}/SKILL.md, beside any files they refer to. Add
// it to a server's Skills.
type {{Type}} struct{}

// Path is the skill's directory, under resources/.
func ({{Type}}) Path() string {
	return "skills/{{skill}}"
}
`,
}

const appViewStub = `<!DOCTYPE html>
<html lang="en">
<head>
    <meta charset="utf-8">
    <meta name="viewport" content="width=device-width, initial-scale=1">
    <title>{{ .Title }}</title>
    {{ mcpApp }}
    <script type="module">
    createMcpApp(async (app) => {
        document.getElementById('run-btn').addEventListener('click', async () => {
            const result = await app.callServerTool('tool-name', {});
            const output = document.getElementById('output');

            if (result.isError) {
                output.textContent = 'Error: ' + (result.content[0]?.text ?? 'Unknown error');
                return;
            }

            output.textContent = result.content[0]?.text ?? '';
        });
    });
    </script>
</head>
<body>
    <div id="app">
        <button id="run-btn">Run</button>
        <p id="output"></p>
    </div>
</body>
</html>
`

const skillStub = `---
name: {{name}}
description: Describe what this skill does and when an agent should use it.
---

# {{Title}}

Write the instructions an agent should follow when using this skill.
`
