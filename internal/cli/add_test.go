// add_test.go covers the add command: flag parsing at upstream parity, the
// flag rulings (--full-depth notice, --metadata/--subagent rejection), and
// an end-to-end install against a fake HTTP server. Tests never touch the
// real network or real agent directories.
package cli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unpx/internal/fetch"
)

const testSkillMD = `---
name: pdf
description: Extract text from PDFs
---

# pdf skill
`

// TestParseAddArgs covers flag parsing for each implemented add flag.
func TestParseAddArgs(t *testing.T) {
	tests := []struct {
		name    string
		argv    []string
		check   func(t *testing.T, o *addOptions)
		wantErr string
	}{
		{
			name: "source positional", argv: []string{"owner/repo"},
			check: func(t *testing.T, o *addOptions) {
				if o.source != "owner/repo" {
					t.Errorf("source = %q", o.source)
				}
			},
		},
		{name: "global short", argv: []string{"-g", "x"}, check: func(t *testing.T, o *addOptions) {
			if !o.global {
				t.Error("global not set")
			}
		}},
		{name: "global long", argv: []string{"--global", "x"}, check: func(t *testing.T, o *addOptions) {
			if !o.global {
				t.Error("global not set")
			}
		}},
		{name: "yes short", argv: []string{"-y", "x"}, check: func(t *testing.T, o *addOptions) {
			if !o.yes {
				t.Error("yes not set")
			}
		}},
		{name: "yes long", argv: []string{"--yes", "x"}, check: func(t *testing.T, o *addOptions) {
			if !o.yes {
				t.Error("yes not set")
			}
		}},
		{name: "list", argv: []string{"-l", "x"}, check: func(t *testing.T, o *addOptions) {
			if !o.list {
				t.Error("list not set")
			}
		}},
		{name: "all", argv: []string{"--all", "x"}, check: func(t *testing.T, o *addOptions) {
			if !o.all {
				t.Error("all not set")
			}
		}},
		{name: "json", argv: []string{"--json", "x"}, check: func(t *testing.T, o *addOptions) {
			if !o.json {
				t.Error("json not set")
			}
		}},
		{name: "copy", argv: []string{"--copy", "x"}, check: func(t *testing.T, o *addOptions) {
			if !o.copy {
				t.Error("copy not set")
			}
		}},
		{name: "full-depth", argv: []string{"--full-depth", "x"}, check: func(t *testing.T, o *addOptions) {
			if !o.fullDepth {
				t.Error("fullDepth not set")
			}
		}},
		{
			name: "agent repeated", argv: []string{"-a", "claude-code", "--agent", "codex", "x"},
			check: func(t *testing.T, o *addOptions) {
				if len(o.agents) != 2 || o.agents[0] != "claude-code" || o.agents[1] != "codex" {
					t.Errorf("agents = %v", o.agents)
				}
			},
		},
		{
			name: "agent csv", argv: []string{"-a", "claude-code,codex", "x"},
			check: func(t *testing.T, o *addOptions) {
				if len(o.agents) != 2 {
					t.Errorf("agents = %v", o.agents)
				}
			},
		},
		{
			name: "agent equals", argv: []string{"--agent=codex", "x"},
			check: func(t *testing.T, o *addOptions) {
				if len(o.agents) != 1 || o.agents[0] != "codex" {
					t.Errorf("agents = %v", o.agents)
				}
			},
		},
		{name: "skill flag", argv: []string{"-s", "pdf", "x"}, check: func(t *testing.T, o *addOptions) {
			if len(o.skills) != 1 || o.skills[0] != "pdf" {
				t.Errorf("skills = %v", o.skills)
			}
		}},
		{name: "rename", argv: []string{"--rename", "pdf2", "x"}, check: func(t *testing.T, o *addOptions) {
			if o.rename != "pdf2" {
				t.Errorf("rename = %q", o.rename)
			}
		}},
		{name: "rename equals", argv: []string{"--rename=pdf2", "x"}, check: func(t *testing.T, o *addOptions) {
			if o.rename != "pdf2" {
				t.Errorf("rename = %q", o.rename)
			}
		}},
		{name: "metadata rejected", argv: []string{"--metadata", "x"}, wantErr: "no telemetry"},
		{name: "subagent rejected", argv: []string{"--subagent", "x"}, wantErr: "not supported"},
		{name: "unknown flag", argv: []string{"--nope", "x"}, wantErr: "unknown flag"},
		{name: "extra positional", argv: []string{"a", "b"}, wantErr: "unexpected extra argument"},
		{name: "agent missing value", argv: []string{"-a"}, wantErr: "requires a value"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o, err := parseAddArgs(tt.argv)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			tt.check(t, o)
		})
	}
}

// TestMetadataExitCode verifies --metadata is a usage error (exit 2).
func TestMetadataExitCode(t *testing.T) {
	var out, errOut bytes.Buffer
	code := Main([]string{"add", "--metadata", "foo", "owner/repo"}, &out, &errOut)
	if code != ExitUsage {
		t.Errorf("exit = %d, want 2", code)
	}
	if !strings.Contains(errOut.String(), "no telemetry") {
		t.Errorf("stderr = %q", errOut.String())
	}
}

// TestFullDepthNotice verifies --full-depth prints the no-op notice.
func TestFullDepthNotice(t *testing.T) {
	var out, errOut bytes.Buffer
	// Use an unresolvable source so the flow errors after the notice; the
	// notice must already be on stderr.
	code := Main([]string{"add", "-y", "--full-depth", "nope.invalid/nope"}, &out, &errOut)
	if !strings.Contains(errOut.String(), "--full-depth is a no-op") {
		t.Errorf("stderr missing notice: %q", errOut.String())
	}
	if code == ExitUsage {
		t.Errorf("--full-depth must be accepted, got usage error")
	}
}

// tarGzForAdd builds a gzipped tar of name→content files under a top dir.
func tarGzForAdd(t *testing.T, top string, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{Name: top + "/" + name, Mode: 0o644, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestAddEndToEnd installs a skill from a fake codeload server into a temp
// project dir and verifies store, links, and lock.
func TestAddEndToEnd(t *testing.T) {
	payload := tarGzForAdd(t, "repo-main", map[string]string{"SKILL.md": testSkillMD})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	// Point the fetcher's HTTP client at the fake server and rewrite hosts.
	restore := stubHTTPClient(srv)
	defer restore()

	// Run inside a temp project dir.
	tmp := t.TempDir()
	origWd, _ := os.Getwd()
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWd) }()

	// -y with -a: no prompts.
	var out, errOut bytes.Buffer
	code := Main([]string{"add", "-y", "-a", "claude-code", "owner/repo"}, &out, &errOut)
	if code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}

	// Store copy exists.
	store := filepath.Join(tmp, ".agents", "skills", "pdf")
	if _, err := os.Stat(filepath.Join(store, "SKILL.md")); err != nil {
		t.Errorf("store SKILL.md: %v", err)
	}
	// Agent link exists and resolves.
	agentSkill := filepath.Join(tmp, ".claude", "skills", "pdf")
	if _, err := os.Stat(filepath.Join(agentSkill, "SKILL.md")); err != nil {
		t.Errorf("agent SKILL.md via link: %v", err)
	}
	// Lock entry written.
	lockData, err := os.ReadFile(filepath.Join(tmp, "unpx-lock.json"))
	if err != nil {
		t.Fatalf("lock: %v", err)
	}
	if !strings.Contains(string(lockData), `"pdf"`) {
		t.Errorf("lock missing pdf entry: %s", lockData)
	}
	if !strings.Contains(string(lockData), `"claude-code"`) {
		t.Errorf("lock missing agent: %s", lockData)
	}
	adopted, err := lockReadForTest(filepath.Join(tmp, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	entry := adopted.Skills["pdf"]
	if adopted.Version != 2 || entry.ComputedHash == "" || entry.RemoteHash != entry.ComputedHash || len(entry.AgentHashes) != 0 {
		t.Errorf("remote v2 baselines = %+v", entry)
	}
}

func TestAddCopyModeRecordsIndependentAgentBaseline(t *testing.T) {
	payload := tarGzForAdd(t, "repo-main", map[string]string{
		"SKILL.md":                  testSkillMD,
		"node_modules/pkg/index.js": "excluded from agent copies",
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer srv.Close()
	defer stubHTTPClient(srv)()
	tmp := t.TempDir()
	chdir(t, tmp)

	var out, errOut bytes.Buffer
	if code := Main([]string{"add", "-y", "--copy", "-a", "claude-code", "owner/repo"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	adopted, err := lockReadForTest(filepath.Join(tmp, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	entry := adopted.Skills["pdf"]
	canonicalHash, err := computeHash(filepath.Join(tmp, ".agents", "skills", "pdf"))
	if err != nil {
		t.Fatal(err)
	}
	agentHash, err := computeHash(filepath.Join(tmp, ".claude", "skills", "pdf"))
	if err != nil {
		t.Fatal(err)
	}
	if entry.RemoteHash != entry.ComputedHash || entry.ComputedHash != canonicalHash {
		t.Errorf("copy canonical baselines = %+v, canonical hash %q", entry, canonicalHash)
	}
	if entry.AgentHashes["claude-code"] != agentHash || agentHash == canonicalHash {
		t.Errorf("copy agent baseline = %q, actual %q, canonical %q", entry.AgentHashes["claude-code"], agentHash, canonicalHash)
	}
}

func TestAddArchiveExtractionConfirmation(t *testing.T) {
	for _, tt := range []struct {
		name    string
		approve bool
	}{
		{name: "approved", approve: true},
		{name: "cancelled"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			payload := tarGzForAdd(t, "repo-main", map[string]string{
				"SKILL.md":    testSkillMD,
				"support.txt": "second",
			})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write(payload)
			}))
			defer srv.Close()
			restoreHTTP := stubHTTPClient(srv)
			defer restoreHTTP()

			tmp := t.TempDir()
			origWd, _ := os.Getwd()
			if err := os.Chdir(tmp); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = os.Chdir(origWd) }()
			t.Setenv("SKILLS_EXTRACT_MAX_FILES", "1")

			originalOptions := sourceFetchOptions
			sourceFetchOptions = func() fetch.Options {
				return fetch.Options{ConfirmExtraction: func(message string, initial bool) (bool, error) {
					for _, want := range []string{"2 entries", "73 uncompressed bytes"} {
						if !strings.Contains(message, want) {
							t.Errorf("confirmation %q does not contain %q", message, want)
						}
					}
					if initial {
						t.Error("confirmation must default to cancellation")
					}
					return tt.approve, nil
				}}
			}
			defer func() { sourceFetchOptions = originalOptions }()

			var out, errOut bytes.Buffer
			code := Main([]string{"add", "-y", "-a", "claude-code", "owner/repo"}, &out, &errOut)
			if !tt.approve {
				if code != ExitError || !strings.Contains(errOut.String(), "archive extraction cancelled") {
					t.Fatalf("exit = %d, stderr = %q; want cancellation", code, errOut.String())
				}
				if _, err := os.Stat(filepath.Join(tmp, "unpx-lock.json")); !os.IsNotExist(err) {
					t.Errorf("cancelled installation wrote a lock: %v", err)
				}
				if _, err := os.Stat(filepath.Join(tmp, ".agents", "skills", "pdf")); !os.IsNotExist(err) {
					t.Errorf("cancelled installation wrote a skill: %v", err)
				}
				return
			}
			if code != ExitOK {
				t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
			}
			for _, name := range []string{"SKILL.md", "support.txt"} {
				if _, err := os.Stat(filepath.Join(tmp, ".agents", "skills", "pdf", name)); err != nil {
					t.Errorf("approved installation missing %s: %v", name, err)
				}
			}
		})
	}
}

func TestAddLargeArchiveDuplicateNameParity(t *testing.T) {
	const duplicateSkill = `---
name: impeccable
description: duplicate priority test
---

# impeccable
`
	payload := tarGzForAdd(t, "repo-main", map[string]string{
		"skills/winner/SKILL.md":          duplicateSkill,
		"skills/winner/origin.txt":        "standard-priority",
		".agents/skills/loser/SKILL.md":   duplicateSkill,
		".agents/skills/loser/origin.txt": "agent-priority",
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/owner/repo/tar.gz/HEAD" {
			t.Errorf("request path = %q, want fake codeload path", r.URL.Path)
		}
		_, _ = w.Write(payload)
	}))
	defer srv.Close()
	restoreHTTP := stubHTTPClient(srv)
	defer restoreHTTP()

	for _, tt := range []struct {
		name    string
		approve bool
	}{
		{name: "cancellation does not install"},
		{name: "approval installs upstream priority copy", approve: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tmp := t.TempDir()
			origWd, _ := os.Getwd()
			if err := os.Chdir(tmp); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = os.Chdir(origWd) }()
			t.Setenv("SKILLS_EXTRACT_MAX_FILES", "3")

			originalOptions := sourceFetchOptions
			sourceFetchOptions = func() fetch.Options {
				return fetch.Options{ConfirmExtraction: func(message string, initial bool) (bool, error) {
					for _, want := range []string{"4 entries", "uncompressed bytes"} {
						if !strings.Contains(message, want) {
							t.Errorf("confirmation %q does not contain %q", message, want)
						}
					}
					if initial {
						t.Error("confirmation must default to cancellation")
					}
					return tt.approve, nil
				}}
			}
			defer func() { sourceFetchOptions = originalOptions }()

			var out, errOut bytes.Buffer
			code := Main([]string{"add", "-y", "-a", "claude-code", "-s", "impeccable", "owner/repo"}, &out, &errOut)
			store := filepath.Join(tmp, ".agents", "skills", "impeccable")
			lockFile := filepath.Join(tmp, "unpx-lock.json")
			if !tt.approve {
				if code != ExitError || !strings.Contains(errOut.String(), "archive extraction cancelled") {
					t.Fatalf("exit = %d, stderr = %q; want cancellation", code, errOut.String())
				}
				if _, err := os.Stat(store); !os.IsNotExist(err) {
					t.Errorf("cancelled installation wrote a skill: %v", err)
				}
				if _, err := os.Stat(lockFile); !os.IsNotExist(err) {
					t.Errorf("cancelled installation wrote a lock: %v", err)
				}
				return
			}

			if code != ExitOK {
				t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
			}
			origin, err := os.ReadFile(filepath.Join(store, "origin.txt"))
			if err != nil {
				t.Fatalf("installed origin: %v", err)
			}
			if string(origin) != "standard-priority" {
				t.Errorf("installed origin = %q, want standard-priority", origin)
			}
			lk, err := lockReadForTest(lockFile)
			if err != nil {
				t.Fatalf("read lock: %v", err)
			}
			if len(lk.Skills) != 1 {
				t.Fatalf("lock skills = %d, want 1: %#v", len(lk.Skills), lk.Skills)
			}
			entry, ok := lk.Skills["impeccable"]
			if !ok {
				t.Fatalf("lock missing impeccable entry: %#v", lk.Skills)
			}
			wantHash, err := computeHash(store)
			if err != nil {
				t.Fatalf("hash installed skill: %v", err)
			}
			if entry.ComputedHash != wantHash {
				t.Errorf("lock hash = %q, want installed priority-copy hash %q", entry.ComputedHash, wantHash)
			}
		})
	}
}

func TestAddYesDoesNotBypassNoninteractiveArchiveRejection(t *testing.T) {
	payload := tarGzForAdd(t, "repo-main", map[string]string{
		"SKILL.md":    testSkillMD,
		"support.txt": "second",
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer srv.Close()
	restoreHTTP := stubHTTPClient(srv)
	defer restoreHTTP()

	tmp := t.TempDir()
	origWd, _ := os.Getwd()
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWd) }()
	t.Setenv("SKILLS_EXTRACT_MAX_FILES", "1")
	originalOptions := sourceFetchOptions
	sourceFetchOptions = func() fetch.Options { return fetch.Options{} }
	defer func() { sourceFetchOptions = originalOptions }()

	var out, errOut bytes.Buffer
	code := Main([]string{"add", "-y", "-a", "claude-code", "owner/repo"}, &out, &errOut)
	if code != ExitError {
		t.Fatalf("exit = %d, want %d", code, ExitError)
	}
	for _, want := range []string{"2 entries", "73 uncompressed bytes", "interactive confirmation required"} {
		if !strings.Contains(errOut.String(), want) {
			t.Errorf("stderr %q does not contain %q", errOut.String(), want)
		}
	}
	if _, err := os.Stat(filepath.Join(tmp, "unpx-lock.json")); !os.IsNotExist(err) {
		t.Errorf("rejected installation wrote a lock: %v", err)
	}
}

// TestAddSameNameOverwrite verifies upstream's recorded behavior: adding a
// skill whose name already exists in the lock overwrites (the lock-owned
// path passes the ownership check).
func TestAddSameNameOverwrite(t *testing.T) {
	payload := tarGzForAdd(t, "repo-main", map[string]string{"SKILL.md": testSkillMD})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer srv.Close()
	restore := stubHTTPClient(srv)
	defer restore()

	tmp := t.TempDir()
	origWd, _ := os.Getwd()
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWd) }()

	var out, errOut bytes.Buffer
	for i := 0; i < 2; i++ {
		out.Reset()
		errOut.Reset()
		code := Main([]string{"add", "-y", "-a", "claude-code", "owner/repo"}, &out, &errOut)
		if code != ExitOK {
			t.Fatalf("run %d: exit = %d, stderr = %q", i, code, errOut.String())
		}
	}
}

// TestAddLocalLinkMode verifies a local source installs in link mode: the
// canonical store entry links back to the original folder, the lock records
// mode "link", and the hash covers the resolved source tree (regression:
// hashing the canonical symlink itself used to fail with "is a directory").
func TestAddLocalLinkMode(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "myskill")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "SKILL.md"), []byte(testSkillMD), 0o644); err != nil {
		t.Fatal(err)
	}

	proj := filepath.Join(tmp, "proj")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	origWd, _ := os.Getwd()
	if err := os.Chdir(proj); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWd) }()

	var out, errOut bytes.Buffer
	code := Main([]string{"add", "-y", "-a", "claude-code", src}, &out, &errOut)
	if code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}

	lockData, err := os.ReadFile(filepath.Join(proj, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(lockData), `"mode":"link"`) {
		t.Errorf("lock should record link mode: %s", lockData)
	}
	adopted, err := lockReadForTest(filepath.Join(proj, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if adopted.Version != 2 || adopted.Skills["pdf"].ComputedHash == "" || adopted.Skills["pdf"].RemoteHash != "" {
		t.Errorf("local v2 baselines = %+v", adopted.Skills["pdf"])
	}
	// Canonical entry is a link back to the source (symlink on Unix,
	// junction on Windows — os.Lstat does not flag junctions as symlinks
	// on all Go versions, so resolution is the portable proof).
	if _, err := os.Stat(filepath.Join(proj, ".agents", "skills", "pdf", "SKILL.md")); err != nil {
		t.Errorf("canonical entry must resolve to the source: %v", err)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Lstat(filepath.Join(proj, ".agents", "skills", "pdf"))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			t.Error("canonical store entry should be a symlink in link mode")
		}
	}
}

// stubHTTPClient points the fetch package's client at srv and rewrites any
// request host to it. Returns a restore function.
func stubHTTPClient(srv *httptest.Server) func() {
	return stubFetchClient(srv)
}
