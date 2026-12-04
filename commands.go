package mcp

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"

	laravel "go.laravel.com"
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

	return ServeStdio(ctx, server, os.Stdin, c.Stdout())
}

// Inspector opens the MCP Inspector for a server, to try its tools,
// resources, and prompts.
type Inspector struct {
	servers *Servers
}

func (*Inspector) Name() string { return "mcp:inspector" }
func (*Inspector) Description() string {
	return "Open the MCP Inspector for a server, to try its tools, resources, and prompts"
}

func (*Inspector) Arguments() []laravel.Argument {
	return []laravel.Argument{{Name: "server", Description: "A local server's handle, or a web server's path such as /mcp/weather", Required: true}}
}

func (i *Inspector) Run(ctx context.Context, c *console.Console) error {
	name := c.Args[0]
	path := "/" + strings.TrimLeft(name, "/")

	var arguments []string
	switch {
	case i.servers.local[name] != nil:
		executable, err := os.Executable()
		if err != nil {
			return err
		}
		c.Infof("Starting the MCP Inspector for the local server `%s`.", name)
		c.Note("Command", executable)
		c.Note("Arguments", "mcp:start "+name)
		arguments = []string{executable, "mcp:start", name}
	case i.servers.served(path):
		url := appURL(ctx, path)
		c.Infof("Starting the MCP Inspector for the web server at %s.", url)
		c.Note("Transport", "Streamable HTTP")
		c.Note("URL", url)
		c.Note("Auth", "Add an Authorization header if the route requires one.")
	default:
		known := append([]string{}, i.servers.handles...)
		for _, w := range i.servers.web {
			known = append(known, w.path)
		}
		c.Errorf("No MCP server is registered as `%s`. Registered: %s.", name, registered(known))

		return console.Exit(1)
	}

	inspector := exec.CommandContext(ctx, "npx", append([]string{"@modelcontextprotocol/inspector"}, arguments...)...)
	inspector.Stdin, inspector.Stdout, inspector.Stderr = os.Stdin, c.Stdout(), c.Stderr()

	return inspector.Run()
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
