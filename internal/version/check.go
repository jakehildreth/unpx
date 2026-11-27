// Package version implements the unpx version check (SPEC.md Version
// Check): a HEAD request to the releases/latest URL, no redirects, the tag
// read from the Location header, 1s timeout, silent skip on any failure.
// The check runs on every invocation except the help/version short-circuits
// (handled in cmd/unpx) and is disabled by UNPX_NO_UPDATE_CHECK=1.
package version

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// latestReleaseURL is the releases/latest endpoint; a var so tests can pin a
// fake server.
var latestReleaseURL = "https://github.com/jakehildreth/unpx/releases/latest"

// client never follows redirects: the tag lives in the Location header of
// the first response. The 1s timeout keeps the check invisible on slow or
// absent networks.
var client = &http.Client{
	Timeout: time.Second,
	CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// Check runs the version check against the real endpoint unless disabled.
// It is the production entry point; any failure is silent.
func Check(current string, errOut io.Writer) {
	if os.Getenv("UNPX_NO_UPDATE_CHECK") == "1" {
		return
	}
	maybeNotify(latestReleaseURL, current, errOut)
}

// maybeNotify HEADs url, extracts the release tag from Location, and prints
// a one-line notice when the tag is newer than current. Every failure mode
// (network, timeout, malformed tag) returns silently.
func maybeNotify(url, current string, errOut io.Writer) {
	resp, err := client.Head(url)
	if err != nil {
		return
	}
	defer func() { _ = resp.Body.Close() }()

	loc := resp.Header.Get("Location")
	if loc == "" {
		return
	}
	tag := loc[strings.LastIndex(loc, "/")+1:]
	if compareCalVer(tag, current) > 0 {
		_, _ = fmt.Fprintf(errOut, "unpx %s is available (you have %s); upgrade: %s\n",
			tag, current, installHint())
	}
}

// installHint returns the OS-appropriate install command for the notice.
func installHint() string {
	if runtime.GOOS == "windows" {
		return "irm https://github.com/jakehildreth/unpx/releases/latest/download/install.ps1 | iex"
	}
	return "curl -fsSL https://github.com/jakehildreth/unpx/releases/latest/download/install.sh | sh"
}

// compareCalVer compares two CalVer tags (yyyy.M.dHHmm) numerically left to
// right. Returns 1 when a > b, -1 when a < b, 0 when equal or when either
// side is not CalVer (a dev build never nags, an unparseable tag never
// nags).
func compareCalVer(a, b string) int {
	pa, okA := splitCalVer(a)
	pb, okB := splitCalVer(b)
	if !okA || !okB {
		return 0
	}
	for i := range pa {
		switch {
		case pa[i] > pb[i]:
			return 1
		case pa[i] < pb[i]:
			return -1
		}
	}
	return 0
}

// splitCalVer parses "yyyy.M.dHHmm" into its numeric parts.
func splitCalVer(tag string) ([3]int, bool) {
	var parts [3]int
	segs := strings.Split(strings.TrimPrefix(tag, "v"), ".")
	if len(segs) != 3 {
		return parts, false
	}
	for i, s := range segs {
		n, err := strconv.Atoi(s)
		if err != nil {
			return parts, false
		}
		parts[i] = n
	}
	return parts, true
}
