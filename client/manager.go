package client

import (
	"errors"
	"maps"
	"slices"
	"sync"
	"time"
)

// Config describes a named client of a [Manager]: a web server by URL, or a
// local server by Command.
//
//	manager := client.NewManager(map[string]client.Config{
//		"github": {
//			URL:     "https://api.githubcopilot.com/mcp/",
//			Token:   os.Getenv("MCP_GITHUB_TOKEN"),
//			Headers: map[string]string{"X-MCP-Readonly": "true"},
//		},
//		"playwright": {Command: "npx", Args: []string{"-y", "@playwright/mcp@latest", "--headless"}},
//	})
type Config struct {
	// URL is a web server's endpoint.
	URL string
	// Token is a bearer token for a web server.
	Token string
	// Headers are sent to a web server with every request. Empty values are
	// skipped.
	Headers map[string]string
	// OAuth lets a web client get access tokens through [Client.OAuth].
	OAuth *OAuthConfig

	// Command starts a local server, with Args.
	Command string
	Args    []string
	// Env adds environment variables to a local server's process. Empty
	// values are skipped.
	Env map[string]string

	// Timeout is how long to wait for each response. Zero keeps the default
	// of 30 seconds.
	Timeout time.Duration
	// Cache caches results servers mark cacheable, such as LaravelCache("").
	Cache Cache
	// CachePartition separates private cached results of clients with the
	// same credentials.
	CachePartition string
	// ProtocolVersion pins the protocol version.
	ProtocolVersion string
	// Tools filters the tools the client offers and calls.
	Tools ToolFilter
	// Options are further options, applied last.
	Options []Option
}

// ToolFilter filters a client's tools by name patterns, in which * matches
// anything.
type ToolFilter struct {
	// Only offers only the tools that match. Nil offers every tool; an empty
	// list offers none.
	Only []string
	// Except hides the tools that match.
	Except []string
}

// Factory builds a client, such as a fake one for tests.
type Factory func() (*Client, error)

// Manager builds named clients, from their [Config] or a registered
// [Factory], and keeps each one it built. It's safe for concurrent use.
type Manager struct {
	mu        sync.Mutex
	configs   map[string]Config
	factories map[string]Factory
	clients   map[string]*Client
	options   []Option
}

// NewManager returns a manager of the clients configs describes, each built
// with options before its own.
func NewManager(configs map[string]Config, options ...Option) *Manager {
	return &Manager{
		configs:   maps.Clone(configs),
		factories: map[string]Factory{},
		clients:   map[string]*Client{},
		options:   options,
	}
}

// Register builds the client named name with factory from now on, in place
// of its Config. A client the manager built by that name before is closed.
func (m *Manager) Register(name string, factory Factory) {
	m.mu.Lock()
	previous := m.clients[name]
	delete(m.clients, name)
	m.factories[name] = factory
	m.mu.Unlock()

	if previous != nil {
		_ = previous.Close()
	}
}

// Fake makes the client named name client from now on, such as one the
// clienttest package returns, for tests of code that uses the manager.
func (m *Manager) Fake(name string, client *Client) {
	m.Register(name, func() (*Client, error) { return client, nil })
}

// Client is the client named name, built on first use and kept.
func (m *Manager) Client(name string) (*Client, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if client, ok := m.clients[name]; ok {
		return client, nil
	}
	client, err := m.build(name)
	if err != nil {
		return nil, err
	}
	m.clients[name] = client

	return client, nil
}

// Build builds a new client named name, which the manager doesn't keep.
func (m *Manager) Build(name string) (*Client, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.build(name)
}

// Names are the names of the configured and registered clients, sorted.
func (m *Manager) Names() []string {
	m.mu.Lock()
	defer m.mu.Unlock()

	names := slices.Collect(maps.Keys(m.configs))
	for name := range m.factories {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)

	return names
}

// DisconnectAll closes every client the manager built and forgets them, so
// they're built again when next used.
func (m *Manager) DisconnectAll() error {
	m.mu.Lock()
	clients := m.clients
	m.clients = map[string]*Client{}
	m.mu.Unlock()

	var errs []error
	for _, client := range clients {
		errs = append(errs, client.Close())
	}

	return errors.Join(errs...)
}

func (m *Manager) build(name string) (*Client, error) {
	var client *Client
	if factory, ok := m.factories[name]; ok {
		built, err := factory()
		if err != nil {
			return nil, err
		}
		if built == nil {
			return nil, clientErrorf("The factory of MCP client [%s] returned no client.", name)
		}
		client = built
	} else if cfg, ok := m.configs[name]; ok {
		built, err := m.fromConfig(name, cfg)
		if err != nil {
			return nil, err
		}
		client = built
	} else {
		return nil, clientErrorf("MCP client [%s] has not been registered.", name)
	}
	client.name = name

	return client, nil
}

func (m *Manager) fromConfig(name string, cfg Config) (*Client, error) {
	options := slices.Clone(m.options)
	if cfg.Timeout > 0 {
		options = append(options, WithTimeout(cfg.Timeout))
	}
	if cfg.Cache != nil {
		options = append(options, WithCache(cfg.Cache), WithCachePartition(cfg.CachePartition))
	}
	if cfg.ProtocolVersion != "" {
		options = append(options, WithProtocolVersion(cfg.ProtocolVersion))
	}
	if cfg.Tools.Only != nil {
		options = append(options, OnlyTools(cfg.Tools.Only...))
	}
	if cfg.Tools.Except != nil {
		options = append(options, ExceptTools(cfg.Tools.Except...))
	}

	switch {
	case cfg.URL != "":
		options = append(options, WithHeaders(filled(cfg.Headers)))
		if cfg.Token != "" {
			options = append(options, WithToken(cfg.Token))
		}
		if cfg.OAuth != nil {
			options = append(options, WithOAuth(*cfg.OAuth))
		}
		options = append(options, cfg.Options...)

		return Web(cfg.URL, options...), nil
	case cfg.Command != "":
		options = append(options, WithEnv(filled(cfg.Env)))
		options = append(options, cfg.Options...)

		return Local(cfg.Command, cfg.Args, options...), nil
	}

	return nil, clientErrorf("MCP client [%s] must define a [URL] or [Command].", name)
}

// filled are the entries with values.
func filled(values map[string]string) map[string]string {
	kept := map[string]string{}
	for key, value := range values {
		if value != "" {
			kept[key] = value
		}
	}

	return kept
}
