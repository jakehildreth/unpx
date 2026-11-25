// Package fetch_test exercises the HTTP fetchers against a fake server.
// Tests never touch skills.sh, GitHub, or any real network (SPEC.md).
package fetch

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const skillMD = `---
name: pdf
description: Extract text from PDFs
---

# pdf skill
`

// tarWriter wraps archive/tar.Writer for tests.
type tarWriter struct{ w *tar.Writer }

func newTarWriter(gw *gzip.Writer) *tarWriter { return &tarWriter{w: tar.NewWriter(gw)} }

func (t *tarWriter) addFile(tb testing.TB, name, content string) {
	tb.Helper()
	if err := t.w.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content))}); err != nil {
		tb.Fatal(err)
	}
	if _, err := t.w.Write([]byte(content)); err != nil {
		tb.Fatal(err)
	}
}

func (t *tarWriter) close(tb testing.TB) {
	tb.Helper()
	if err := t.w.Close(); err != nil {
		tb.Fatal(err)
	}
}

// zipArchive builds a zip containing name→content files under a top dir.
func zipArchive(t *testing.T, top string, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for name, content := range files {
		f, err := w.Create(top + "/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// tarGz builds a gzipped tar of name→content files under a top dir.
func tarGz(t *testing.T, top string, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := newTarWriter(gw)
	for name, content := range files {
		tw.addFile(t, top+"/"+name, content)
	}
	tw.close(t)
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestDownloadSkillMD verifies a raw SKILL.md download lands as kind skill-md.
func TestDownloadSkillMD(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(skillMD))
	}))
	defer srv.Close()

	got, err := Download(srv.URL, Options{})
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	defer func() { _ = os.RemoveAll(got.TempDir) }()
	if got.Kind != KindSkillMD {
		t.Errorf("Kind = %q, want skill-md", got.Kind)
	}
	data, err := os.ReadFile(filepath.Join(got.RootDir, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != skillMD {
		t.Errorf("SKILL.md content mismatch")
	}
}

// TestDownloadZip verifies a zip archive extracts to kind archive with the
// single top-level directory unwrapped.
func TestDownloadZip(t *testing.T) {
	payload := zipArchive(t, "repo-main", map[string]string{
		"SKILL.md":       skillMD,
		"scripts/run.sh": "#!/bin/sh\n",
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	got, err := Download(srv.URL, Options{})
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	defer func() { _ = os.RemoveAll(got.TempDir) }()
	if got.Kind != KindArchive {
		t.Errorf("Kind = %q, want archive", got.Kind)
	}
	// Single top-level dir is unwrapped.
	if _, err := os.Stat(filepath.Join(got.RootDir, "SKILL.md")); err != nil {
		t.Errorf("SKILL.md not at unwrapped root: %v (rootDir=%s)", err, got.RootDir)
	}
	if _, err := os.Stat(filepath.Join(got.RootDir, "scripts", "run.sh")); err != nil {
		t.Errorf("nested file missing: %v", err)
	}
}

// TestDownloadTarGz verifies a tar.gz archive extracts to kind archive.
func TestDownloadTarGz(t *testing.T) {
	payload := tarGz(t, "repo-main", map[string]string{"SKILL.md": skillMD})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	got, err := Download(srv.URL, Options{})
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	defer func() { _ = os.RemoveAll(got.TempDir) }()
	if got.Kind != KindArchive {
		t.Errorf("Kind = %q, want archive", got.Kind)
	}
}

// TestDownloadZipSlipRejected verifies a zip with a traversal entry is refused.
func TestDownloadZipSlipRejected(t *testing.T) {
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	// Zip-slip: path escapes the extract dir.
	f, err := w.Create("../evil.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("pwned")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(buf.Bytes())
	}))
	defer srv.Close()

	_, derr := Download(srv.URL, Options{})
	if derr == nil {
		t.Fatal("zip with traversal entry must be rejected")
	}
	if !strings.Contains(derr.Error(), "unsafe") {
		t.Errorf("error should report unsafe path, got: %v", derr)
	}
}

// TestDownloadHTTPError verifies a non-2xx response is a clear error.
func TestDownloadHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	_, err := Download(srv.URL, Options{})
	if err == nil {
		t.Fatal("404 must error")
	}
	if !strings.Contains(err.Error(), "404") {
		t.Errorf("error should carry the status, got: %v", err)
	}
}

// TestDownloadEmpty verifies an empty body is rejected.
func TestDownloadEmpty(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {}))
	defer srv.Close()

	_, err := Download(srv.URL, Options{})
	if err == nil {
		t.Fatal("empty body must error")
	}
}

// TestGitURLNotSupported verifies generic git URLs return the specified
// "not yet supported" error until the go-git fallback lands (SPEC.md M2).
func TestGitURLNotSupported(t *testing.T) {
	_, err := Download("https://gitlab.example.com/group/repo.git", Options{})
	if err == nil {
		t.Fatal("generic git URL must error")
	}
	if !strings.Contains(err.Error(), "not yet supported") {
		t.Errorf("error should say not yet supported, got: %v", err)
	}
}
