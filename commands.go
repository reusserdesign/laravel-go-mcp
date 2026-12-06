package mcp

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/console"
)

// Start serves a local MCP server over stdin and stdout. MCP clients run it
// for you, as `laravel mcp:start weather` or `./app mcp:start weather`.
type Start struct {
	servers *Servers
}

func (*Start) Name() string        { return "mcp:start" }
func (*Start) Description() string { return "Start a local MCP server over stdin and stdout" }
func (*Start) LongRunning() bool   { return true }

func (*Start) Arguments() []laravel.Argument {
	return []laravel.Argument{{Name: "handle", Description: "The handle the server is registered under with mcp.Local", Required: true}}
}

// Run reads os.Stdin directly: the console leaves its Input unset when
// stdin is a pipe, which is how MCP clients start the command.
func (s *Start) Run(ctx context.Context, c *console.Console) error {
	handle := c.Args[0]
	server, ok := s.servers.local[handle]
	if !ok {
		return fmt.Errorf("No local MCP server is registered as `%s`. Registered: %s.", handle, registered(s.servers.handles))
	}
	for _, channel := range config.From(ctx).Log.Channels {
		if strings.EqualFold(channel.Name, "stdout") {
			return errors.New("LOG_CHANNEL includes stdout, where log lines would corrupt the MCP messages. Log to stderr or a file instead, such as LOG_CHANNEL=stderr.")
		}
	}

	return ServeStdio(ctx, server, os.Stdin, c.Stdout())
}

// Inspector opens the MCP Inspector for a server, to try its tools,
// resources, and prompts. It needs npx.
type Inspector struct {
	servers *Servers
	host    string
	port    string
}

func (*Inspector) Name() string { return "mcp:inspector" }
func (*Inspector) Description() string {
	return "Open the MCP Inspector for a server, to try its tools, resources, and prompts"
}

func (*Inspector) Arguments() []laravel.Argument {
	return []laravel.Argument{{Name: "server", Description: "A local server's handle, a web server's path such as /mcp/weather, or any server's URL", Required: true}}
}

// Flags are the address the Inspector's own web page listens on.
func (i *Inspector) Flags(flags *flag.FlagSet) {
	flags.StringVar(&i.host, "host", "", "The `address` the Inspector binds to")
	flags.StringVar(&i.port, "port", "", "The `port` the Inspector binds to")
}

// runInspector runs the MCP Inspector. Tests replace it.
var runInspector = func(ctx context.Context, c *console.Console, env []string, args ...string) error {
	inspector := exec.CommandContext(ctx, "npx", args...)
	inspector.Stdin, inspector.Stdout, inspector.Stderr = os.Stdin, c.Stdout(), c.Stderr()
	inspector.Env = append(os.Environ(), env...)

	return inspector.Run()
}

func (i *Inspector) Run(ctx context.Context, c *console.Console) error {
	name := c.Args[0]
	path := "/" + strings.TrimLeft(name, "/")
	known := append([]string{}, i.servers.handles...)
	for _, w := range i.servers.web {
		known = append(known, w.path)
	}

	// With one server, inspect it whatever it was called.
	if len(known) == 1 && !strings.Contains(name, "://") && i.servers.local[name] == nil && !i.servers.served(path) {
		name, path = known[0], "/"+strings.TrimLeft(known[0], "/")
	}

	var env []string
	if i.host != "" {
		env = append(env, "HOST="+i.host)
	}
	if i.port != "" {
		env = append(env, "CLIENT_PORT="+i.port)
	}

	var server map[string]any
	switch {
	case i.servers.local[name] != nil:
		executable, err := os.Executable()
		if err != nil {
			return err
		}
		c.Infof("Starting the MCP Inspector for the local server `%s`.", name)
		c.Note("Transport", "STDIO")
		c.Note("Command", executable)
		c.Note("Arguments", "mcp:start "+name)
		server = map[string]any{"type": "stdio", "command": executable, "args": []string{"mcp:start", name}}
	case strings.HasPrefix(name, "http://") || strings.HasPrefix(name, "https://") || i.servers.served(path):
		url := name
		if !strings.Contains(name, "://") {
			url = appURL(ctx, path)
		}
		c.Infof("Starting the MCP Inspector for the web server at %s.", url)
		c.Note("Transport", "Streamable HTTP")
		c.Note("URL", url)
		c.Note("Auth", "Add an Authorization header if the route requires one.")
		if strings.HasPrefix(url, "https://") {
			c.Note("Secure", "The Inspector won't check the server's certificate, so a local site's self-signed one works.")
			env = append(env, "NODE_TLS_REJECT_UNAUTHORIZED=0")
		}
		name = strings.Trim(strings.ReplaceAll(strings.TrimPrefix(strings.TrimPrefix(name, "https://"), "http://"), "/", "-"), "-")
		server = map[string]any{"type": "http", "url": url}
	default:
		c.Errorf("No MCP server is registered as `%s`. Registered: %s.", c.Args[0], registered(known))

		return console.Exit(1)
	}
	server["protocolEra"] = "modern"

	file, err := os.CreateTemp("", "mcp-inspector-*.json")
	if err != nil {
		return fmt.Errorf("writing the MCP Inspector configuration: %w", err)
	}
	defer os.Remove(file.Name())
	encoded, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{name: server}}, jsontext.WithIndent("  "))
	if _, err := file.Write(encoded); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	c.Note("Config", file.Name())

	return runInspector(ctx, c, env, "@modelcontextprotocol/inspector", "--config", file.Name(), "--server", name)
}

// List lists the servers the application serves, and what each offers.
type List struct {
	servers *Servers
}

func (*List) Name() string        { return "mcp:list" }
func (*List) Description() string { return "List the MCP servers and what each offers" }

// Run shows a table of the servers. With -v, it also lists each server's
// tools, resources, prompts, and skills.
func (l *List) Run(ctx context.Context, c *console.Console) error {
	type served struct {
		transport, where string
		server           *Server
	}
	var all []served
	for _, w := range l.servers.web {
		all = append(all, served{"web", w.path, w.server})
	}
	for _, handle := range l.servers.handles {
		all = append(all, served{"local", handle, l.servers.local[handle]})
	}
	if len(all) == 0 {
		c.Info("No MCP servers are registered. Add one with mcp.Web or mcp.Local, or create one with make:mcp-server.")

		return nil
	}

	rows := make([][]string, len(all))
	for i, each := range all {
		rows[i] = []string{
			each.transport, each.where, each.server.Name, each.server.version(),
			strconv.Itoa(len(each.server.Tools)), strconv.Itoa(len(each.server.Resources)),
			strconv.Itoa(len(each.server.Prompts)), strconv.Itoa(len(each.server.Skills)),
		}
	}
	c.Table([]string{"Transport", "Path or handle", "Server", "Version", "Tools", "Resources", "Prompts", "Skills"}, rows)

	if c.Verbosity < console.Verbose {
		return nil
	}
	for _, each := range all {
		c.NewLine()
		c.Linef("%s (%s)", each.server.Name, each.where)
		for _, tool := range each.server.Tools {
			c.Linef("  tool      %s", ToolName(tool))
		}
		for _, resource := range each.server.Resources {
			c.Linef("  resource  %s", ResourceURI(resource))
		}
		for _, prompt := range each.server.Prompts {
			c.Linef("  prompt    %s", PromptName(prompt))
		}
		for _, skill := range each.server.Skills {
			c.Linef("  skill     %s", skill.Path())
		}
	}

	return nil
}

func (s *Servers) served(path string) bool {
	for _, w := range s.web {
		if w.path == path {
			return true
		}
	}

	return false
}

func registered(names []string) string {
	if len(names) == 0 {
		return "none"
	}

	return strings.Join(names, ", ")
}
