// Package cli — testseam.go holds seams the tests use to redirect the fetch package's
// HTTP traffic to a fake server.
package cli

import (
	"net/http"
	"net/http/httptest"
	"strings"

	"unpx/internal/fetch"
	"unpx/internal/lock"
)

// stubFetchClient points the fetch package's HTTP client at srv and rewrites
// any request's scheme+host to it, keeping the path. Returns a restore
// function.
func stubFetchClient(srv *httptest.Server) func() {
	c := srv.Client()
	c.Transport = rewriteHostTransport{base: c.Transport, target: srv.URL}
	return fetch.SetHTTPClientForTest(c)
}

// rewriteHostTransport rewrites any request's scheme+host to target, keeping
// the path (same approach as fetch's tests).
type rewriteHostTransport struct {
	base   http.RoundTripper
	target string
}

func (rt rewriteHostTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := rt.base
	if base == nil {
		base = http.DefaultTransport
	}
	clone := req.Clone(req.Context())
	clone.URL.Scheme = "http"
	clone.URL.Host = strings.TrimPrefix(rt.target, "http://")
	return base.RoundTrip(clone)
}

// lockReadForTest reads an unpx lock for assertions.
func lockReadForTest(path string) (*lock.File, error) {
	return lock.Read(path)
}
