// Package fetch — github.go fetches GitHub repo archives over HTTPS without the GitHub API:
// codeload.github.com/<owner>/<repo>/tar.gz/<ref> serves any branch, tag, or
// commit SHA and does not count against the API rate limit. Auth resolution
// follows SPEC.md Decision 10: GITHUB_TOKEN, then GH_TOKEN, then
// `gh auth token` when gh is on PATH. The token is sent only to github.com
// and codeload.github.com hosts, never logged, never placed in a URL.
package fetch

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// execCommand is a seam for tests to fake `gh`.
var execCommand = exec.Command

// githubToken resolves a GitHub API token per SPEC.md Decision 10.
// Returns "" when no token is available.
func githubToken() string {
	if t := os.Getenv("GITHUB_TOKEN"); t != "" {
		return t
	}
	if t := os.Getenv("GH_TOKEN"); t != "" {
		return t
	}
	return ghAuthToken()
}

// ghAuthToken runs `gh auth token` when gh is on PATH. Empty on any failure.
func ghAuthToken() string {
	if _, err := exec.LookPath("gh"); err != nil {
		return ""
	}
	cmd := execCommand("gh", "auth", "token")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// isGitHubHost reports whether host is a github.com host allowed to receive
// the auth token.
func isGitHubHost(host string) bool {
	host = strings.ToLower(host)
	return host == "github.com" ||
		host == "codeload.github.com" ||
		host == "api.github.com" ||
		host == "raw.githubusercontent.com" ||
		host == "objects.githubusercontent.com"
}

// GitHubArchive downloads the tarball for owner/repo at ref from
// codeload.github.com and extracts it, unwrapping the single top-level
// directory GitHub adds (<repo>-<ref>/). An empty ref fetches the default
// branch via the literal ref "HEAD". The result is always KindArchive.
func GitHubArchive(ownerRepo, ref string, opts Options) (*Result, error) {
	if ref == "" {
		ref = "HEAD"
	}
	base := os.Getenv("UNPX_GITHUB_ARCHIVE_BASE_URL")
	if base == "" {
		base = "https://codeload.github.com"
	}
	url := fmt.Sprintf("%s/%s/tar.gz/%s", strings.TrimRight(base, "/"), ownerRepo, ref)
	return downloadWithAuth(url, opts)
}

// downloadWithAuth is Download plus a Bearer token when the URL host is a
// GitHub host and a token is resolvable.
func downloadWithAuth(url string, opts Options) (*Result, error) {
	return download(url, opts, authHeaderFor(url))
}

// authHeaderFor returns the Authorization header value for url, or "".
func authHeaderFor(url string) string {
	if !strings.HasPrefix(url, "https://") {
		return ""
	}
	host := url[len("https://"):]
	if i := strings.IndexByte(host, '/'); i >= 0 {
		host = host[:i]
	}
	if !isGitHubHost(host) {
		return ""
	}
	tok := githubToken()
	if tok == "" {
		return ""
	}
	return "Bearer " + tok
}
