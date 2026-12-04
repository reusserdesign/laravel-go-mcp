package mcp_test

import (
	"bufio"
	"encoding/json/v2"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	mcp "github.com/reusserdesign/laravel-go-mcp"
)

// exchange writes each message as a line, closes the input, and reads every
// line the server writes back.
func exchange(t *testing.T, messages ...string) []map[string]any {
	t.Helper()

	ctx := newApp(t).Context()
	in, write := io.Pipe()
	read, out := io.Pipe()

	served := make(chan error, 1)
	go func() {
		served <- mcp.ServeStdio(ctx, weather(), in, out)
		out.Close()
	}()
	go func() {
		for _, message := range messages {
			_, _ = io.WriteString(write, message+"\n")
		}
		write.Close()
	}()

	var received []map[string]any
	lines := bufio.NewScanner(read)
	for lines.Scan() {
		var message map[string]any
		if err := json.Unmarshal(lines.Bytes(), &message); err != nil {
			t.Fatalf("the server wrote a line that isn't JSON: %v: %s", err, lines.Text())
		}
		received = append(received, message)
	}
	if err := <-served; err != nil {
		t.Fatal(err)
	}

	return received
}

func line(t *testing.T, value any) string {
	return string(body(t, value))
}

func find(messages []map[string]any, match func(map[string]any) bool) map[string]any {
	for _, message := range messages {
		if match(message) {
			return message
		}
	}

	return nil
}

func TestRequestsAreAnsweredOneLineEach(t *testing.T) {
	call := rpc("tools/call", map[string]any{"name": "import-cities", "arguments": map[string]any{}})
	call["id"] = "call"

	received := exchange(t,
		line(t, rpc("server/discover", map[string]any{})),
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		line(t, call),
		"{broken",
	)

	discover := find(received, func(m map[string]any) bool { return m["id"] == float64(1) })
	equal(t, path(discover, "result.supportedVersions"), []any{"2026-07-28"})

	progress := 0
	for _, message := range received {
		if message["method"] == "notifications/progress" {
			progress++
		}
	}
	equal(t, progress, 2)

	answer := find(received, func(m map[string]any) bool { return m["id"] == "call" })
	equal(t, path(answer, "result.content.0.text"), "All cities imported.")

	parseError := find(received, func(m map[string]any) bool { return m["error"] != nil })
	equal(t, path(parseError, "error.code"), float64(-32700))

	if len(received) != 5 {
		t.Errorf("received %d messages, want 5: %v", len(received), received)
	}
}

func TestLegacyClientsInitializeOverStdio(t *testing.T) {
	received := exchange(t, line(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      0,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": "2025-11-25",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "x", "version": "1"},
		},
	}))

	equal(t, path(received[0], "result.protocolVersion"), "2025-11-25")
}

func TestCancelledRequestsGetNoAnswer(t *testing.T) {
	slow := rpc("tools/call", map[string]any{"name": "slow", "arguments": map[string]any{}})
	slow["id"] = 42

	started := time.Now()
	received := exchange(t, line(t, slow), line(t, map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/cancelled",
		"params":  map[string]any{"requestId": 42, "reason": "The user stopped waiting."},
	}))

	if len(received) != 0 {
		t.Errorf("a cancelled request was answered: %v", received)
	}
	if time.Since(started) > 10*time.Second {
		t.Error("the cancelled tool kept running")
	}
}

func TestStartingAnUnknownServerFails(t *testing.T) {
	newApp(t).Command("mcp:start nope").
		AssertFailed().
		AssertErrorOutputContains("No local MCP server is registered as `nope`. Registered: weather.")
}

func TestStartServesStdin(t *testing.T) {
	client := newApp(t)

	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdin := os.Stdin
	os.Stdin = read
	t.Cleanup(func() { os.Stdin = stdin; read.Close() })

	_, _ = io.WriteString(write, line(t, rpc("server/discover", map[string]any{}))+"\n")
	write.Close()

	res := client.Command("mcp:start weather").AssertSuccessful()
	output := strings.TrimSpace(res.Stdout)
	var answer map[string]any
	if err := json.Unmarshal([]byte(output), &answer); err != nil {
		t.Fatalf("mcp:start wrote %q: %v", output, err)
	}
	equal(t, path(answer, "result.serverInfo"), nil)
	equal(t, path(answer, "result.supportedVersions"), []any{"2026-07-28"})
}
