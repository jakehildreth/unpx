// check_test.go covers the version check: CalVer comparison, the one-line
// newer-version notice, silent failure, and the skip conditions (SPEC.md
// Version Check).
package version

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestCompareCalVer covers numeric left-to-right CalVer comparison; a string
// compare breaks on 2026.9 vs 2026.11.
func TestCompareCalVer(t *testing.T) {
	tests := []struct {
		a, b string
		want int
	}{
		{"2026.11.271200", "2026.9.101200", 1}, // string compare would say <
		{"2026.9.101200", "2026.11.271200", -1},
		{"2026.11.271200", "2026.11.271200", 0},
		{"2026.11.271201", "2026.11.271200", 1},
		{"2027.1.10000", "2026.12.312359", 1},
		{"dev", "2026.11.271200", 0}, // non-CalVer never updates
		{"", "2026.11.271200", 0},
		{"2026.11.271200", "dev", 0},
	}
	for _, tt := range tests {
		t.Run(tt.a+" vs "+tt.b, func(t *testing.T) {
			if got := compareCalVer(tt.a, tt.b); got != tt.want {
				t.Errorf("compareCalVer(%q, %q) = %d, want %d", tt.a, tt.b, got, tt.want)
			}
		})
	}
}

// latestServer serves a releases/latest HEAD with a Location redirect.
func latestServer(t *testing.T, location string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead {
			t.Errorf("method = %s, want HEAD", r.Method)
		}
		w.Header().Set("Location", location)
		w.WriteHeader(http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestNewerVersionNotices verifies a newer tag prints exactly one stderr
// line with the install command.
func TestNewerVersionNotices(t *testing.T) {
	srv := latestServer(t, "https://github.com/jakehildreth/unpx/releases/tag/2027.1.10000")
	var errOut bytes.Buffer
	maybeNotify(srv.URL, "2026.11.271200", &errOut)

	lines := strings.Count(strings.TrimRight(errOut.String(), "\n"), "\n") + 1
	if errOut.Len() == 0 {
		t.Fatal("no notice printed")
	}
	if lines != 1 {
		t.Errorf("notice lines = %d, want 1: %q", lines, errOut.String())
	}
	if !strings.Contains(errOut.String(), "2027.1.10000") {
		t.Errorf("notice missing tag: %q", errOut.String())
	}
	if !strings.Contains(errOut.String(), "install") {
		t.Errorf("notice missing install command: %q", errOut.String())
	}
}

// TestCurrentVersionSilent verifies an up-to-date or newer local build
// prints nothing.
func TestCurrentVersionSilent(t *testing.T) {
	for _, tag := range []string{"2026.11.271200", "2025.1.10000"} {
		srv := latestServer(t, "https://github.com/jakehildreth/unpx/releases/tag/"+tag)
		var errOut bytes.Buffer
		maybeNotify(srv.URL, "2026.11.271200", &errOut)
		if errOut.Len() != 0 {
			t.Errorf("tag %s: unexpected output %q", tag, errOut.String())
		}
	}
}

// TestFailureIsSilent verifies an unreachable server prints nothing and
// returns promptly.
func TestFailureIsSilent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	srv.Close() // unreachable

	var errOut bytes.Buffer
	start := time.Now()
	maybeNotify(srv.URL, "2026.11.271200", &errOut)
	if errOut.Len() != 0 {
		t.Errorf("unexpected output: %q", errOut.String())
	}
	if time.Since(start) > 5*time.Second {
		t.Error("check blocked too long")
	}
}

// TestNoRedirects verifies the check reads Location without following the
// redirect (the redirect target is not requested).
func TestNoRedirects(t *testing.T) {
	followed := false
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		followed = true
	}))
	defer target.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", target.URL+"/releases/tag/2027.1.10000")
		w.WriteHeader(http.StatusFound)
	}))
	defer srv.Close()

	var errOut bytes.Buffer
	maybeNotify(srv.URL, "2026.11.271200", &errOut)
	if followed {
		t.Error("redirect was followed")
	}
	if !strings.Contains(errOut.String(), "2027.1.10000") {
		t.Errorf("tag not read from Location: %q", errOut.String())
	}
}
