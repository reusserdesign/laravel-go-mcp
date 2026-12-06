package mcp_test

import (
	"bytes"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/laraveltest"

	mcp "github.com/reusserdesign/laravel-go-mcp"
)

func TestListShowsEachServerAndWhatItOffers(t *testing.T) {
	newApp(t).Command("mcp:list").
		AssertSuccessful().
		AssertOutputContains("/mcp/weather").
		AssertOutputContains("/mcp/private").
		AssertOutputContains("Weather Server").
		AssertOutputContains("local").
		AssertOutputMissing("current-weather")

	newApp(t).Command("mcp:list -v").
		AssertSuccessful().
		AssertOutputContains("tool      current-weather").
		AssertOutputContains("resource  weather://cities/{city}").
		AssertOutputContains("prompt    describe-weather")
}

func TestListSaysWhenThereAreNoServers(t *testing.T) {
	laraveltest.New(t, laravel.Options{Packages: []laravel.Package{mcp.New()}}).
		Command("mcp:list").
		AssertSuccessful().
		AssertErrorOutputContains("No MCP servers are registered.")
}

func TestStartRefusesToLogToStdout(t *testing.T) {
	newApp(t, laraveltest.Env(map[string]string{"LOG_CHANNEL": "stderr,stdout"})).
		Command("mcp:start weather").
		AssertFailed().
		AssertErrorOutputContains("LOG_CHANNEL includes stdout")
}

func TestOversizedBodiesAreRefused(t *testing.T) {
	newApp(t).
		WithHeader("Mcp-Protocol-Version", version).
		PostBody("/mcp/weather", "application/json", bytes.Repeat([]byte(" "), 3<<20)).
		AssertStatus(413).
		AssertJSONPath("error.message", "Invalid Request: the request body is too large.")
}
