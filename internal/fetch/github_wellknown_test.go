// github_test.go and wellknown_test.go exercise the GitHub archive fetcher,
// token resolution, and well-known discovery against fake servers. No real
// network (SPEC.md).
package fetch

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestFetchGitHubArchive verifies a codeload-style tar.gz download extracts
// and unwraps the <repo>-<ref> top directory.
func TestGitHubArchive(t *testing.T) {
	payload := tarGz(t, "skills-main", map[string]string{"SKILL.md": skillMD})

	// Redirect codeload.github.com to the fake server via the client seam.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/vercel-labs/skills/tar.gz/main" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	origClient := httpClient
	httpClient = srv.Client()
	defer func() { httpClient = origClient }()

	// Point the fetcher at the fake server: rewrite the URL host.
	origTransport := httpClient.Transport
	httpClient.Transport = rewriteHostTransport{base: origTransport, target: srv.URL}
	defer func() { httpClient.Transport = origTransport }()

	got, err := GitHubArchive("vercel-labs/skills", "main", Options{})
	if err != nil {
		t.Fatalf("FetchGitHubArchive: %v", err)
	}
	defer func() { _ = os.RemoveAll(got.TempDir) }()
	if got.Kind != KindArchive {
		t.Errorf("Kind = %q, want archive", got.Kind)
	}
	if _, err := os.Stat(filepath.Join(got.RootDir, "SKILL.md")); err != nil {
		t.Errorf("SKILL.md missing at unwrapped root: %v", err)
	}
}

func TestGitHubArchiveBaseURLDoesNotSendCredentials(t *testing.T) {
	payload := tarGz(t, "repo-main", map[string]string{"SKILL.md": skillMD})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/owner/repo/tar.gz/main" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("authorization sent to fake host: %q", got)
		}
		_, _ = w.Write(payload)
	}))
	defer srv.Close()
	t.Setenv("UNPX_GITHUB_ARCHIVE_BASE_URL", srv.URL)
	t.Setenv("GITHUB_TOKEN", "must-not-leak")
	originalClient := httpClient
	httpClient = srv.Client()
	defer func() { httpClient = originalClient }()

	got, err := GitHubArchive("owner/repo", "main", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(got.TempDir) }()
	if _, err := os.Stat(filepath.Join(got.RootDir, "SKILL.md")); err != nil {
		t.Fatal(err)
	}
}

// rewriteHostTransport rewrites any request's scheme+host to target, keeping
// the path, so tests can exercise GitHub URL construction without DNS.
type rewriteHostTransport struct {
	base   http.RoundTripper
	target string // e.g. http://127.0.0.1:port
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

// TestAuthHeaderSentOnlyToGitHubHosts verifies the token goes to github.com
// hosts and never to third-party hosts, and never into the URL.
func TestAuthHeaderSentOnlyToGitHubHosts(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "secret-token-123")

	var gotAuth, gotURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotURL = r.URL.String()
		_, _ = w.Write(tarGz(t, "repo-main", map[string]string{"SKILL.md": skillMD}))
	}))
	defer srv.Close()

	origClient := httpClient
	httpClient = srv.Client()
	httpClient.Transport = rewriteHostTransport{target: srv.URL}
	defer func() { httpClient = origClient }()

	if _, err := GitHubArchive("o/r", "main", Options{}); err != nil {
		t.Fatalf("FetchGitHubArchive: %v", err)
	}
	if gotAuth != "Bearer secret-token-123" {
		t.Errorf("Authorization = %q, want Bearer token on GitHub host", gotAuth)
	}
	if strings.Contains(gotURL, "secret-token-123") {
		t.Errorf("token leaked into URL: %s", gotURL)
	}
}

// TestAuthHeaderAbsentForThirdParty verifies well-known and plain downloads
// never carry the GitHub token.
func TestAuthHeaderAbsentForThirdParty(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "secret-token-123")

	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(skillMD))
	}))
	defer srv.Close()

	// Plain Download (no auth path) against the fake server directly.
	got, err := Download(srv.URL+"/SKILL.md", Options{})
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	defer func() { _ = os.RemoveAll(got.TempDir) }()
	if gotAuth != "" {
		t.Errorf("third-party request carried Authorization %q", gotAuth)
	}
}

// TestAuthHeaderAbsentWithoutToken verifies no Authorization header is sent
// when no token resolves.
func TestAuthHeaderAbsentWithoutToken(t *testing.T) {
	// Block the gh fallback: stub the exec seam to fail.
	origExec := execCommand
	execCommand = func(_ string, _ ...string) *exec.Cmd {
		return exec.Command("false")
	}
	defer func() { execCommand = origExec }()
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write(tarGz(t, "repo-main", map[string]string{"SKILL.md": skillMD}))
	}))
	defer srv.Close()

	origClient := httpClient
	httpClient = srv.Client()
	httpClient.Transport = rewriteHostTransport{target: srv.URL}
	defer func() { httpClient = origClient }()

	if _, err := GitHubArchive("o/r", "main", Options{}); err != nil {
		t.Fatalf("FetchGitHubArchive: %v", err)
	}
	if gotAuth != "" {
		t.Errorf("Authorization = %q without any token", gotAuth)
	}
}

// TestWellKnownLegacyIndex verifies legacy v0.1.0 discovery: index at
// /.well-known/agent-skills/index.json, then per-file fetch.
func TestWellKnownLegacyIndex(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/agent-skills/index.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"skills": []map[string]any{{
					"name":        "pdf",
					"description": "Extract text from PDFs",
					"files":       []string{"SKILL.md", "scripts/run.sh"},
				}},
			})
		case "/.well-known/agent-skills/pdf/SKILL.md":
			_, _ = w.Write([]byte(skillMD))
		case "/.well-known/agent-skills/pdf/scripts/run.sh":
			_, _ = w.Write([]byte("#!/bin/sh\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	idx, err := DiscoverWellKnown(srv.URL)
	if err != nil {
		t.Fatalf("FetchWellKnownIndex: %v", err)
	}
	if len(idx.Entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(idx.Entries))
	}
	e := idx.Entries[0]
	if e.Version != "0.1.0" || e.Name != "pdf" {
		t.Errorf("entry = %+v", e)
	}

	res, err := WellKnownSkill(e, Options{})
	if err != nil {
		t.Fatalf("FetchWellKnownSkill: %v", err)
	}
	defer func() { _ = os.RemoveAll(res.TempDir) }()
	for _, p := range []string{"SKILL.md", "scripts/run.sh"} {
		if _, err := os.Stat(filepath.Join(res.RootDir, p)); err != nil {
			t.Errorf("missing %s: %v", p, err)
		}
	}
}

// TestWellKnownLegacyFallback verifies the legacy .well-known/skills path is
// probed when agent-skills is absent.
func TestWellKnownLegacyFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/.well-known/skills/index.json" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"skills": []map[string]any{{
					"name":        "pdf",
					"description": "d",
					"files":       []string{"SKILL.md"},
				}},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	idx, err := DiscoverWellKnown(srv.URL)
	if err != nil {
		t.Fatalf("FetchWellKnownIndex: %v", err)
	}
	if idx.Entries[0].WellKnownPath != ".well-known/skills" {
		t.Errorf("WellKnownPath = %q", idx.Entries[0].WellKnownPath)
	}
}

// TestWellKnownV2SkillMD verifies v0.2.0 skill-md artifacts with digest
// verification.
func TestWellKnownV2SkillMD(t *testing.T) {
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(skillMD)))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/agent-skills/index.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"$schema": discoverySchemaV2,
				"skills": []map[string]any{{
					"name":        "pdf",
					"description": "d",
					"type":        "skill-md",
					"url":         "pdf/SKILL.md",
					"digest":      digest,
				}},
			})
		case "/.well-known/agent-skills/pdf/SKILL.md":
			_, _ = w.Write([]byte(skillMD))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	idx, err := DiscoverWellKnown(srv.URL)
	if err != nil {
		t.Fatalf("FetchWellKnownIndex: %v", err)
	}
	res, err := WellKnownSkill(idx.Entries[0], Options{})
	if err != nil {
		t.Fatalf("FetchWellKnownSkill: %v", err)
	}
	defer func() { _ = os.RemoveAll(res.TempDir) }()
	if res.Kind != KindSkillMD {
		t.Errorf("Kind = %q, want skill-md", res.Kind)
	}
}

// TestWellKnownV2Archive verifies v0.2.0 archive artifacts extract and
// unwrap.
func TestWellKnownV2Archive(t *testing.T) {
	payload := zipArchive(t, "pkg", map[string]string{"SKILL.md": skillMD})
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(payload))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/agent-skills/index.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"$schema": discoverySchemaV2,
				"skills": []map[string]any{{
					"name":        "pkg",
					"description": "d",
					"type":        "archive",
					"url":         "pkg.zip",
					"digest":      digest,
				}},
			})
		case "/.well-known/agent-skills/pkg.zip":
			_, _ = w.Write(payload)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	idx, err := DiscoverWellKnown(srv.URL)
	if err != nil {
		t.Fatalf("FetchWellKnownIndex: %v", err)
	}
	res, err := WellKnownSkill(idx.Entries[0], Options{})
	if err != nil {
		t.Fatalf("FetchWellKnownSkill: %v", err)
	}
	defer func() { _ = os.RemoveAll(res.TempDir) }()
	if res.Kind != KindArchive {
		t.Errorf("Kind = %q, want archive", res.Kind)
	}
	if _, err := os.Stat(filepath.Join(res.RootDir, "SKILL.md")); err != nil {
		t.Errorf("SKILL.md missing: %v", err)
	}
}

func TestWellKnownV2ArchivesMeasureBeforeExtraction(t *testing.T) {
	files := map[string]string{"SKILL.md": skillMD, "second.txt": "second"}
	tests := []struct {
		name    string
		payload []byte
	}{
		{name: "zip", payload: zipArchive(t, "pkg", files)},
		{name: "tar", payload: tarArchive(t, "pkg", files)},
		{name: "tar.gz", payload: tarGz(t, "pkg", files)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tempRoot := t.TempDir()
			t.Setenv("TMPDIR", tempRoot)
			srv := servePayload(t, tt.payload)
			entry := WellKnownEntry{
				Version:     "0.2.0",
				Name:        "pkg",
				Type:        "archive",
				ArtifactURL: srv.URL,
				Digest:      fmt.Sprintf("sha256:%x", sha256.Sum256(tt.payload)),
			}

			_, err := WellKnownSkill(entry, Options{ExtractMaxFiles: 1})
			if err == nil {
				t.Fatal("over-entry well-known archive must be rejected")
			}
			for _, want := range []string{"measure well-known archive", "2 entries", "uncompressed bytes", "configured entry limit 1", "interactive confirmation required"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err, want)
				}
			}
			entries, readErr := os.ReadDir(tempRoot)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if len(entries) != 0 {
				t.Errorf("rejected measurement left files behind: %v", entries)
			}
		})
	}
}

// TestWellKnownV2DigestMismatch verifies a tampered artifact is refused.
func TestWellKnownV2DigestMismatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/agent-skills/index.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"$schema": discoverySchemaV2,
				"skills": []map[string]any{{
					"name":        "pdf",
					"description": "d",
					"type":        "skill-md",
					"url":         "pdf/SKILL.md",
					"digest":      "sha256:" + strings.Repeat("0", 64),
				}},
			})
		default:
			_, _ = w.Write([]byte(skillMD))
		}
	}))
	defer srv.Close()

	idx, err := DiscoverWellKnown(srv.URL)
	if err != nil {
		t.Fatalf("FetchWellKnownIndex: %v", err)
	}
	_, err = WellKnownSkill(idx.Entries[0], Options{})
	if err == nil {
		t.Fatal("digest mismatch must error")
	}
	if !strings.Contains(err.Error(), "digest mismatch") {
		t.Errorf("error = %v", err)
	}
}

// TestWellKnownPathScopedIndex verifies path-relative probing: a base URL
// with a path probes <base>/.well-known/agent-skills/index.json first.
func TestWellKnownPathScopedIndex(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/docs/.well-known/agent-skills/index.json" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"skills": []map[string]any{{
					"name":        "pdf",
					"description": "d",
					"files":       []string{"SKILL.md"},
				}},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	idx, err := DiscoverWellKnown(srv.URL + "/docs")
	if err != nil {
		t.Fatalf("FetchWellKnownIndex: %v", err)
	}
	if idx.BaseURL != srv.URL+"/docs" {
		t.Errorf("BaseURL = %q", idx.BaseURL)
	}
}

// TestWellKnownNoIndex verifies ErrNoWellKnownIndex when nothing validates.
func TestWellKnownNoIndex(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	_, err := DiscoverWellKnown(srv.URL)
	if err != ErrNoWellKnownIndex {
		t.Errorf("err = %v, want ErrNoWellKnownIndex", err)
	}
}

// TestWellKnownLegacyUnsafeFileRejected verifies the all-or-nothing legacy
// validation rejects an index containing an unsafe file path.
func TestWellKnownLegacyUnsafeFileRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"skills": []map[string]any{{
				"name":        "pdf",
				"description": "d",
				"files":       []string{"SKILL.md", "../escape.sh"},
			}},
		})
	}))
	defer srv.Close()

	_, err := DiscoverWellKnown(srv.URL)
	if err != ErrNoWellKnownIndex {
		t.Errorf("err = %v, want ErrNoWellKnownIndex (invalid index skipped)", err)
	}
}
