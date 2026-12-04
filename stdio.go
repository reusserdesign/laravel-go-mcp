package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"sync"
)

// ServeStdio serves server over a reader and a writer until the reader ends
// or ctx does: one JSON-RPC message per line in, one per line out. Requests
// run concurrently, and notifications/cancelled cancels one's context and
// drops its answer.
//
// mcp:start serves a local server over stdin and stdout with it; tests and
// custom transports may pass any streams. ctx must carry the application, as
// a command's does.
func ServeStdio(ctx context.Context, server *Server, in io.Reader, out io.Writer) error {
	var writing sync.Mutex
	write := func(m message) error {
		writing.Lock()
		defer writing.Unlock()

		_, err := out.Write(append(encode(m), '\n'))
		return err
	}

	lines, failed := readLines(in)
	running := map[string]context.CancelFunc{}
	var mu sync.Mutex
	var calls sync.WaitGroup
	defer calls.Wait()

	for {
		var line []byte
		select {
		case <-ctx.Done():
			return ctx.Err()
		case next, open := <-lines:
			if !open {
				calls.Wait()
				return <-failed
			}
			line = next
		}

		var peek struct {
			ID     jsontext.Value `json:"id"`
			Method string         `json:"method"`
			Params struct {
				RequestID jsontext.Value `json:"requestId"`
			} `json:"params"`
		}
		_ = json.Unmarshal(line, &peek)

		if peek.Method == "notifications/cancelled" {
			mu.Lock()
			if cancel, ok := running[key(peek.Params.RequestID)]; ok {
				cancel()
			}
			mu.Unlock()
			continue
		}

		callCtx, cancel := context.WithCancel(ctx)
		id := key(peek.ID)
		if len(peek.ID) > 0 {
			mu.Lock()
			running[id] = cancel
			mu.Unlock()
		}

		calls.Go(func() {
			defer cancel()
			answer := server.serve(callCtx, line, call{notify: write})

			mu.Lock()
			delete(running, id)
			mu.Unlock()

			if answer != nil && callCtx.Err() == nil {
				_ = write(answer)
			}
		})
	}
}

// readLines sends each non-empty line of in, then the error that ended
// reading, if any.
func readLines(in io.Reader) (<-chan []byte, <-chan error) {
	lines := make(chan []byte)
	failed := make(chan error, 1)

	go func() {
		defer close(lines)

		scanner := bufio.NewScanner(in)
		scanner.Buffer(make([]byte, 64<<10), 32<<20)
		for scanner.Scan() {
			if line := bytes.TrimSpace(scanner.Bytes()); len(line) > 0 {
				lines <- bytes.Clone(line)
			}
		}
		failed <- scanner.Err()
	}()

	return lines, failed
}

// key identifies a request by its id as JSON text, so 42 and "42" differ.
func key(id jsontext.Value) string {
	compact := bytes.Clone(id)
	_ = (*jsontext.Value)(&compact).Compact()

	return string(compact)
}
