package client_test

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/reusserdesign/laravel-go-mcp/client"
)

// local is a client of the test binary run as a stdio server in mode.
func local(t *testing.T, mode string, options ...client.Option) *client.Client {
	t.Helper()

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	options = append([]client.Option{client.WithEnv(map[string]string{stdioMode: mode})}, options...)
	c := client.Local(executable, []string{"-test.run=^$"}, options...)
	t.Cleanup(func() { _ = c.Close() })

	return c
}

func TestItTalksToALocalServerOverStdio(t *testing.T) {
	c := local(t, "serve", client.WithEnv(map[string]string{"WEATHER_STATION": "KSEA"}))
	ctx := context.Background()

	version, err := c.ProtocolVersion(ctx)
	if err != nil || version != latest {
		t.Fatalf("expected %s, got %s, %v", latest, version, err)
	}
	tools, err := c.Tools(ctx)
	if err != nil || len(tools) != 4 {
		t.Fatalf("expected four tools, got %v, %v", names(tools), err)
	}
	result, err := c.CallTool(ctx, "current-weather", map[string]any{"location": "Seattle"})
	if err != nil || result.Text() != "The weather in Seattle is sunny." {
		t.Fatalf("unexpected result %v, %v", result, err)
	}
	station, err := c.CallTool(ctx, "env", map[string]any{"name": "WEATHER_STATION"})
	if err != nil || station.Text() != "KSEA" {
		t.Fatalf("expected the environment passed on, got %v, %v", station, err)
	}
	if err := c.Ping(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestALocalServerRestartsAfterClose(t *testing.T) {
	c := local(t, "serve")
	ctx := context.Background()

	if err := c.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if c.Connected() {
		t.Fatal("expected the client to disconnect")
	}
	if _, err := c.Prompts(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestASilentLocalServerTimesOut(t *testing.T) {
	c := local(t, "silent", client.WithTimeout(200*time.Millisecond))

	start := time.Now()
	err := c.Connect(context.Background())
	var timeoutErr *client.TimeoutError
	// As in laravel/mcp, a probe that times out falls back to initialize,
	// which times out too.
	if !errors.As(err, &timeoutErr) || timeoutErr.Message != "Timed out while waiting for server response." {
		t.Fatalf("expected a timeout, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("the timeout took %s", elapsed)
	}
}

func TestAQuietLocalServerAnswersAfterAPause(t *testing.T) {
	timeout := 300 * time.Millisecond
	c := local(t, "serve", client.WithTimeout(timeout))
	ctx := context.Background()

	if err := c.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * timeout)
	result, err := c.CallTool(ctx, "current-weather", map[string]any{"location": "Seattle"})
	if err != nil || result.Text() != "The weather in Seattle is sunny." {
		t.Fatalf("expected an answer after the pause, got %v, %v", result, err)
	}
}

func TestALocalServerWritingOnlyToStderrTimesOut(t *testing.T) {
	c := local(t, "stderr", client.WithTimeout(300*time.Millisecond))

	start := time.Now()
	err := c.Connect(context.Background())
	var timeoutErr *client.TimeoutError
	if !errors.As(err, &timeoutErr) {
		t.Fatalf("expected a timeout, got %v", err)
	}
	// The probe and the initialize fallback each wait for one timeout.
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("stderr output kept the wait going for %s", elapsed)
	}
}

func TestASlowLocalServerIsAwaitedWithoutATimeout(t *testing.T) {
	c := local(t, "slow", client.WithTimeout(0))

	if err := c.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestALocalServerThatExitsEarlyReportsItsStderr(t *testing.T) {
	c := local(t, "crash")

	err := c.Connect(context.Background())
	var clientErr *client.ClientError
	if !errors.As(err, &clientErr) {
		t.Fatalf("expected a client error, got %v", err)
	}
	if !contains(err.Error(), "closed its output before sending a complete response") ||
		!contains(err.Error(), "stderr: the server could not find its configuration") {
		t.Fatalf("expected the stderr tail, got %v", err)
	}
}

func TestAMissingCommandFailsToStart(t *testing.T) {
	c := client.Local("/definitely/not/a/command", nil)

	err := c.Connect(context.Background())
	if err == nil || !contains(err.Error(), "Failed to start process [/definitely/not/a/command]. Make sure the command exists.") {
		t.Fatalf("expected a start failure, got %v", err)
	}
}

func TestItAnswersAChattyServersRequestsOverStdio(t *testing.T) {
	c := local(t, "chatty")
	ctx := context.Background()

	version, err := c.ProtocolVersion(ctx)
	if err != nil || version != "2025-11-25" {
		t.Fatalf("expected the legacy handshake, got %s, %v", version, err)
	}
	if _, err := c.Tools(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestACanceledContextStopsWaitingForAResponse(t *testing.T) {
	c := local(t, "silent", client.WithTimeout(0))
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	err := c.Connect(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected the context's error, got %v", err)
	}
}

func TestTheStdioTransportRefusesToSendWhenNotConnected(t *testing.T) {
	transport := client.NewStdioTransport("true")

	if err := transport.Send(context.Background(), []byte(`{}`), nil); err == nil || err.Error() != "Transport is not connected." {
		t.Fatalf("expected a not connected error, got %v", err)
	}
	if _, err := transport.Receive(context.Background()); err == nil {
		t.Fatal("expected a not connected error")
	}
	command, args := transport.Command()
	if command != "true" || len(args) != 0 {
		t.Fatalf("unexpected command %s %v", command, args)
	}
}
