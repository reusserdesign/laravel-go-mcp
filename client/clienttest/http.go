package clienttest

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"

	"go.laravel.com/webtest"
)

// HTTPClient returns an HTTP client whose requests the application under
// test answers in memory, so a web client can reach the application's own MCP
// endpoints over real Streamable HTTP, headers and all:
//
//	app := laraveltest.New(t, bootstrap.Options())
//	c := client.Web("https://app.test/mcp/weather", client.WithHTTPClient(clienttest.HTTPClient(app.Client)))
//
// Any host reaches the application, and redirects are returned rather than
// followed.
func HTTPClient(app *webtest.Client) *http.Client {
	return &http.Client{Transport: roundTripper{app: app.WithoutRedirects()}}
}

type roundTripper struct{ app *webtest.Client }

// RoundTrip sends req to the application and returns its response.
func (rt roundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		var err error
		if body, err = io.ReadAll(req.Body); err != nil {
			return nil, err
		}
		_ = req.Body.Close()
	}

	sent := httptest.NewRequest(req.Method, req.URL.String(), bytes.NewReader(body))
	sent = sent.WithContext(req.Context())
	sent.Header = req.Header.Clone()
	sent.Host = req.URL.Host

	res := rt.app.Do(sent)

	return &http.Response{
		Status:        strconv.Itoa(res.Status) + " " + http.StatusText(res.Status),
		StatusCode:    res.Status,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        res.Header.Clone(),
		Body:          io.NopCloser(strings.NewReader(res.Body)),
		ContentLength: int64(len(res.Body)),
		Request:       req,
	}, nil
}
