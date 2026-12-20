// Package fetch_test exercises the HTTP fetchers against a fake server.
// Tests never touch skills.sh, GitHub, or any real network (SPEC.md).
package fetch

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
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

func newTarWriter(w io.Writer) *tarWriter { return &tarWriter{w: tar.NewWriter(w)} }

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

// zipArchive builds a deflated zip containing name→content files under a top dir.
func zipArchive(t *testing.T, top string, files map[string]string) []byte {
	t.Helper()
	return zipArchiveWithMethod(t, top, files, zip.Deflate)
}

// storedZipArchive builds an uncompressed zip for checksum failure tests.
func storedZipArchive(t *testing.T, top string, files map[string]string) []byte {
	t.Helper()
	return zipArchiveWithMethod(t, top, files, zip.Store)
}

func zipArchiveWithMethod(t *testing.T, top string, files map[string]string, method uint16) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for name, content := range files {
		f, err := w.CreateHeader(&zip.FileHeader{Name: top + "/" + name, Method: method})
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

func tarArchive(t *testing.T, top string, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := newTarWriter(&buf)
	for name, content := range files {
		tw.addFile(t, top+"/"+name, content)
	}
	tw.close(t)
	return buf.Bytes()
}

func v7TarArchive(t *testing.T, top string, files map[string]string, signed bool) []byte {
	t.Helper()
	payload := tarArchive(t, top, files)
	header := payload[:512]
	for i := 257; i < 263; i++ {
		header[i] = 0
	}
	if signed {
		header[265] = 0x80
	}
	for i := 148; i < 156; i++ {
		header[i] = ' '
	}
	checksum := 0
	for _, b := range header {
		if signed {
			checksum += int(int8(b))
		} else {
			checksum += int(b)
		}
	}
	copy(header[148:156], fmt.Sprintf("%06o\x00 ", checksum))
	return payload
}

func servePayload(t *testing.T, payload []byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(payload)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestDownloadMeasuresArchivesBeforeExtraction(t *testing.T) {
	files := map[string]string{"SKILL.md": skillMD, "second.txt": "second"}
	tests := []struct {
		name    string
		payload []byte
	}{
		{name: "zip", payload: zipArchive(t, "repo-main", files)},
		{name: "tar", payload: tarArchive(t, "repo-main", files)},
		{name: "tar.gz", payload: tarGz(t, "repo-main", files)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tempRoot := t.TempDir()
			t.Setenv("TMPDIR", tempRoot)
			srv := servePayload(t, tt.payload)

			_, err := Download(srv.URL, Options{ExtractMaxFiles: 1})
			if err == nil {
				t.Fatal("over-entry archive must be rejected")
			}
			for _, want := range []string{"measure downloaded archive", "2 entries", "uncompressed bytes", "configured entry limit 1", "interactive confirmation required"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err, want)
				}
			}
			if strings.Contains(err.Error(), "neither a SKILL.md nor a supported archive") {
				t.Errorf("recognized archive returned generic error: %v", err)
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

func TestDownloadV7Tar(t *testing.T) {
	for _, tt := range []struct {
		name   string
		signed bool
	}{
		{name: "unsigned checksum"},
		{name: "signed checksum with high-bit header content", signed: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv := servePayload(t, v7TarArchive(t, "repo-main", map[string]string{"SKILL.md": skillMD}, tt.signed))

			got, err := Download(srv.URL, Options{})
			if err != nil {
				t.Fatalf("Download V7 tar: %v", err)
			}
			defer func() { _ = os.RemoveAll(got.TempDir) }()
			if _, err := os.Stat(filepath.Join(got.RootDir, "SKILL.md")); err != nil {
				t.Errorf("SKILL.md missing from V7 tar: %v", err)
			}
		})
	}
}

func TestDownloadOverByteMeasurementError(t *testing.T) {
	srv := servePayload(t, zipArchive(t, "repo-main", map[string]string{"SKILL.md": skillMD}))

	_, err := Download(srv.URL, Options{ExtractMaxBytes: 4})
	if err == nil {
		t.Fatal("over-byte archive must be rejected")
	}
	for _, want := range []string{"1 entry", "67 uncompressed bytes", "configured uncompressed size limit 4 bytes", "interactive confirmation required"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
}

func TestDownloadArchiveExtractionConfirmation(t *testing.T) {
	files := map[string]string{"SKILL.md": skillMD, "second.txt": "second"}
	tests := []struct {
		name         string
		payload      []byte
		approve      bool
		wantErr      string
		wantCallback bool
	}{
		{name: "approved", payload: zipArchive(t, "repo-main", files), approve: true, wantCallback: true},
		{name: "cancelled by default", payload: zipArchive(t, "repo-main", files), wantErr: "archive extraction cancelled", wantCallback: true},
		{name: "corrupt after approval", payload: storedZipArchive(t, "repo-main", files), approve: true, wantErr: "checksum", wantCallback: true},
		{name: "unsafe path", payload: zipArchive(t, "repo-main", map[string]string{"SKILL.md": skillMD, "../escape": "bad"}), wantErr: "unsafe path"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			payload := append([]byte(nil), tt.payload...)
			if tt.name == "corrupt after approval" {
				index := bytes.Index(payload, []byte("second.txtsecond"))
				if index < 0 {
					t.Fatal("stored file content not found")
				}
				payload[index+len("second.txt")] ^= 0xff
			}
			tempRoot := t.TempDir()
			t.Setenv("TMPDIR", tempRoot)
			srv := servePayload(t, payload)
			callbackCalled := false

			got, err := Download(srv.URL, Options{
				ExtractMaxFiles: 1,
				ConfirmExtraction: func(message string, initial bool) (bool, error) {
					callbackCalled = true
					for _, want := range []string{"2 entries", "73 uncompressed bytes"} {
						if !strings.Contains(message, want) {
							t.Errorf("confirmation %q does not contain %q", message, want)
						}
					}
					if initial {
						t.Error("confirmation must default to cancellation")
					}
					return tt.approve, nil
				},
			})
			if callbackCalled != tt.wantCallback {
				t.Errorf("confirmation called = %v, want %v", callbackCalled, tt.wantCallback)
			}
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want %q", err, tt.wantErr)
				}
				entries, readErr := os.ReadDir(tempRoot)
				if readErr != nil {
					t.Fatal(readErr)
				}
				if len(entries) != 0 {
					t.Errorf("failed extraction left files behind: %v", entries)
				}
				return
			}
			if err != nil {
				t.Fatalf("Download: %v", err)
			}
			defer func() { _ = os.RemoveAll(got.TempDir) }()
			for _, name := range []string{"SKILL.md", "second.txt"} {
				if _, statErr := os.Stat(filepath.Join(got.RootDir, name)); statErr != nil {
					t.Errorf("approved extraction missing %s: %v", name, statErr)
				}
			}
		})
	}
}

func TestDownloadTruncatedUSTARHeader(t *testing.T) {
	payload := tarArchive(t, "repo-main", map[string]string{"SKILL.md": skillMD})
	for _, size := range []int{262, 384, 511} {
		t.Run(fmt.Sprintf("%d bytes", size), func(t *testing.T) {
			srv := servePayload(t, payload[:size])
			_, err := Download(srv.URL, Options{})
			if err == nil {
				t.Fatal("truncated USTAR header must be rejected")
			}
			if !strings.Contains(err.Error(), "unexpected EOF") {
				t.Errorf("error should preserve truncation cause, got: %v", err)
			}
			if strings.Contains(err.Error(), "neither a SKILL.md nor a supported archive") {
				t.Errorf("truncated USTAR returned generic error: %v", err)
			}
		})
	}
}

func TestDownloadCorruptArchivesRetainFailureCause(t *testing.T) {
	validZip := zipArchive(t, "repo-main", map[string]string{"SKILL.md": skillMD})
	validTar := tarArchive(t, "repo-main", map[string]string{"SKILL.md": skillMD})
	validTarGz := tarGz(t, "repo-main", map[string]string{"SKILL.md": skillMD})
	corruptTarGz := append([]byte(nil), validTarGz...)
	corruptTarGz[2] = 0
	tests := []struct {
		name    string
		payload []byte
	}{
		{name: "zip", payload: validZip[:len(validZip)-20]},
		{name: "tar", payload: validTar[:len(validTar)-100]},
		{name: "tar.gz", payload: corruptTarGz},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := servePayload(t, tt.payload)
			_, err := Download(srv.URL, Options{})
			if err == nil {
				t.Fatal("corrupt archive must be rejected")
			}
			if strings.Contains(err.Error(), "neither a SKILL.md nor a supported archive") {
				t.Errorf("corrupt archive returned generic error: %v", err)
			}
		})
	}
}

func TestDownloadExtractLimitEnvironmentOverride(t *testing.T) {
	t.Setenv("SKILLS_EXTRACT_MAX_FILES", "1")
	srv := servePayload(t, zipArchive(t, "repo-main", map[string]string{
		"SKILL.md":   skillMD,
		"second.txt": "second",
	}))

	_, err := Download(srv.URL, Options{ExtractMaxFiles: 10})
	if err == nil || !strings.Contains(err.Error(), "configured entry limit 1") {
		t.Fatalf("environment override was not applied: %v", err)
	}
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
	if !errors.Is(err, ErrGitNotSupported) {
		t.Errorf("generic git error = %v, want ErrGitNotSupported", err)
	}
}
