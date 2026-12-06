package client

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"
)

// StdioTransport reaches a local server it starts as a subprocess, writing
// one JSON-RPC message per line to its stdin and reading one per line from
// its stdout. What the process writes to stderr appears in the error when it
// exits before answering.
type StdioTransport struct {
	command string
	args    []string
	env     map[string]string
	timeout time.Duration

	mu   sync.Mutex
	proc *process
}

type process struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	lines   chan []byte
	quit    chan struct{}
	done    chan struct{}
	stderr  *tail
	writing sync.Mutex
}

// NewStdioTransport returns a transport that runs command with args.
func NewStdioTransport(command string, args ...string) *StdioTransport {
	return &StdioTransport{command: command, args: args, env: map[string]string{}, timeout: DefaultTimeout}
}

// SetEnv adds environment variables to the process's, which it otherwise
// inherits from this one.
func (t *StdioTransport) SetEnv(env map[string]string) {
	maps.Copy(t.env, env)
}

// SetTimeout sets how long to wait for each message from the process. Zero
// leaves it to the request's context.
func (t *StdioTransport) SetTimeout(timeout time.Duration) { t.timeout = timeout }

// Command is the command and its arguments.
func (t *StdioTransport) Command() (string, []string) { return t.command, slices.Clone(t.args) }

// Connect starts the process, unless it's running.
func (t *StdioTransport) Connect(context.Context) error {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.proc != nil {
		select {
		case <-t.proc.done:
			t.stop(t.proc)
		default:
			return nil
		}
	}

	cmd := exec.Command(t.command, t.args...)
	if len(t.env) > 0 {
		cmd.Env = os.Environ()
		for _, name := range slices.Sorted(maps.Keys(t.env)) {
			cmd.Env = append(cmd.Env, name+"="+t.env[name])
		}
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return &ClientError{Message: fmt.Sprintf("Failed to start process [%s].", t.command), Err: err}
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return &ClientError{Message: fmt.Sprintf("Failed to start process [%s].", t.command), Err: err}
	}
	stderr := &tail{limit: 8 << 10}
	cmd.Stderr = stderr
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		return &ClientError{Message: fmt.Sprintf("Failed to start process [%s]. Make sure the command exists.", t.command), Err: err}
	}

	p := &process{
		cmd:    cmd,
		stdin:  stdin,
		lines:  make(chan []byte),
		quit:   make(chan struct{}),
		done:   make(chan struct{}),
		stderr: stderr,
	}
	go p.read(stdout)
	t.proc = p

	return nil
}

// read sends each line the process writes until it closes its stdout, then
// waits for it to exit.
func (p *process) read(stdout io.Reader) {
	defer close(p.done)
	defer func() { _ = p.cmd.Wait() }()
	defer close(p.lines)

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64<<10), 32<<20)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		select {
		case p.lines <- bytes.Clone(line):
		case <-p.quit:
			_, _ = io.Copy(io.Discard, stdout)
			return
		}
	}
}

// Send writes message as a line to the process's stdin.
func (t *StdioTransport) Send(_ context.Context, message []byte, _ map[string]string) error {
	t.mu.Lock()
	p := t.proc
	t.mu.Unlock()

	if p == nil {
		return clientErrorf("Transport is not connected.")
	}
	select {
	case <-p.done:
		return clientErrorf("Transport is not connected.")
	default:
	}

	p.writing.Lock()
	defer p.writing.Unlock()
	if _, err := p.stdin.Write(append(bytes.Clone(message), '\n')); err != nil {
		return &ClientError{Message: fmt.Sprintf("Writing to process [%s] failed: %v", t.command, err), Err: err}
	}

	return nil
}

// Receive returns the next line the process writes.
func (t *StdioTransport) Receive(ctx context.Context) ([]byte, error) {
	t.mu.Lock()
	p := t.proc
	t.mu.Unlock()

	if p == nil {
		return nil, clientErrorf("Transport is not connected.")
	}

	var timeout <-chan time.Time
	if t.timeout > 0 {
		timer := time.NewTimer(t.timeout)
		defer timer.Stop()
		timeout = timer.C
	}

	select {
	case line, open := <-p.lines:
		if open {
			p.stderr.Reset()
			return line, nil
		}
		<-p.done
		stderr := strings.TrimSpace(p.stderr.String())
		_ = t.Close()
		message := fmt.Sprintf("Subprocess [%s] closed its output before sending a complete response.", t.command)
		if stderr != "" {
			message += " stderr: " + stderr
		}

		return nil, clientErrorf("%s", message)
	case <-timeout:
		_ = t.Close()
		return nil, &TimeoutError{Message: "Timed out while waiting for server response."}
	case <-ctx.Done():
		return nil, &ClientError{Message: "Waiting for the server's response was canceled: " + ctx.Err().Error(), Err: ctx.Err()}
	}
}

// Close closes the process's stdin and stops it, giving it a moment to exit
// on its own first.
func (t *StdioTransport) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.proc != nil {
		t.stop(t.proc)
		t.proc = nil
	}

	return nil
}

func (t *StdioTransport) stop(p *process) {
	_ = p.stdin.Close()
	select {
	case <-p.done:
	case <-time.After(100 * time.Millisecond):
		close(p.quit)
		_ = p.cmd.Process.Kill()
		<-p.done
		return
	}
	select {
	case <-p.quit:
	default:
		close(p.quit)
	}
}

// Identity is the command and its arguments, with the environment as the
// credentials.
func (t *StdioTransport) Identity(context.Context) (Identity, error) {
	return Identity{
		Server:      map[string]any{"driver": "stdio", "command": t.command, "args": t.args},
		Credentials: map[string]any{"env": t.env},
	}, nil
}

// tail keeps the last bytes written to it.
type tail struct {
	mu    sync.Mutex
	limit int
	buf   []byte
}

func (b *tail) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.buf = append(b.buf, p...)
	if over := len(b.buf) - b.limit; over > 0 {
		b.buf = b.buf[over:]
	}

	return len(p), nil
}

func (b *tail) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return string(b.buf)
}

func (b *tail) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.buf = nil
}
