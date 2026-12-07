// Command conformance-server serves the everything server, for the official
// MCP conformance suite, as the official Go SDK's everything-server does:
//
//	conformance-server -http localhost:3001   # Streamable HTTP at /mcp
//	conformance-server                        # stdio
package main

import (
	"context"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"

	mcp "github.com/reusserdesign/laravel-go-mcp"
	"github.com/reusserdesign/laravel-go-mcp/interop/everything"
)

func main() {
	addr := flag.String("http", "", "serve Streamable HTTP at this address instead of stdio")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	if *addr == "" {
		app, err := everything.App(everything.Env("http://localhost", nil), 0, nil)
		if err != nil {
			log.Fatal(err)
		}
		defer app.Close()
		if err := mcp.ServeStdio(app.Context(ctx), everything.Server(0), os.Stdin, os.Stdout); err != nil && ctx.Err() == nil {
			log.Fatal(err)
		}
		return
	}

	listener, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	// APP_URL names localhost, which the suite sends as the valid origin.
	_, port, _ := net.SplitHostPort(listener.Addr().String())
	app, err := everything.App(everything.Env("http://localhost:"+port, nil), 0, nil)
	if err != nil {
		log.Fatal(err)
	}
	defer app.Close()

	server := &http.Server{Handler: app}
	go func() {
		<-ctx.Done()
		_ = server.Close()
	}()
	log.Printf("Conformance server listening at http://localhost:%s%s", port, everything.Path)
	if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}
