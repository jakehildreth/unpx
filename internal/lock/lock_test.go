package lock

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeJSON is a test helper that writes v as JSON to path, creating parents.
func writeJSON(t *testing.T, path string, v any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestGlobalLockPathXDG verifies the global lock resolves under
// XDG_STATE_HOME when set, else ~/.agents, per the spec.
func TestGlobalLockPathXDG(t *testing.T) {
	xdg := filepath.Join(string(filepath.Separator), "tmp", "xdg-test")
	t.Setenv("XDG_STATE_HOME", xdg)
	got, err := GlobalLockPath()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(xdg, "unpx", ".unpx-lock.json"); got != want {
		t.Errorf("GlobalLockPath() = %q, want %q", got, want)
	}
}

// TestGlobalLockPathHomeFallback verifies the fallback to ~/.agents when
// XDG_STATE_HOME is unset.
func TestGlobalLockPathHomeFallback(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", "")
	_ = os.Unsetenv("XDG_STATE_HOME")
	got, err := GlobalLockPath()
	if err != nil {
		t.Fatal(err)
	}
	home, _ := os.UserHomeDir()
	want := filepath.Join(home, ".agents", ".unpx-lock.json")
	if got != want {
		t.Errorf("GlobalLockPath() = %q, want %q", got, want)
	}
}

// TestRoundTrip verifies a lock written then read yields an identical struct.
func TestRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "unpx-lock.json")
	in := &File{
		Version: 1,
		Skills: map[string]Entry{
			"beta":  {Source: "b/repo", SourceType: "github", ComputedHash: "h2", Mode: ModeCopy, Agents: []string{"codex"}},
			"alpha": {Source: "a/repo", SourceType: "github", ComputedHash: "h1", Mode: ModeSymlink, Agents: []string{"claude-code"}},
		},
	}
	if err := Write(path, in); err != nil {
		t.Fatalf("Write: %v", err)
	}
	out, err := Read(path)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if out.Version != CurrentVersion || CurrentVersion != 2 || len(out.Skills) != len(in.Skills) {
		t.Fatalf("round trip mismatch: %+v", out)
	}
	for name, e := range in.Skills {
		got, ok := out.Skills[name]
		if !ok {
			t.Fatalf("skill %q missing after round trip", name)
		}
		if got.Source != e.Source || got.Mode != e.Mode || got.ComputedHash != e.ComputedHash {
			t.Errorf("skill %q changed: %+v", name, got)
		}
	}
}

func TestV1ConversionSeedsApplicableBaselines(t *testing.T) {
	const hash = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	dir := t.TempDir()
	path := filepath.Join(dir, "unpx-lock.json")
	writeJSON(t, path, map[string]any{
		"version": 1,
		"skills": map[string]any{
			"remote": map[string]any{
				"source": "owner/repo", "sourceType": "github", "computedHash": hash,
				"mode": "copy", "agents": []string{"codex"},
			},
			"linked": map[string]any{
				"source": "owner/repo", "sourceType": "github", "computedHash": hash,
				"mode": "symlink", "agents": []string{"claude-code"},
			},
			"local": map[string]any{
				"source": "../skill", "sourceType": "local", "computedHash": hash,
			},
			"unresolved": map[string]any{
				"source": "owner/repo", "sourceType": "github", "computedHash": "github-tree-sha",
				"mode": "copy", "agents": []string{"codex"},
			},
		},
	})

	f, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if f.Version != 2 {
		t.Fatalf("version = %d, want 2", f.Version)
	}
	remote := f.Skills["remote"]
	if remote.ComputedHash != hash || remote.RemoteHash != hash || remote.AgentHashes["codex"] != hash {
		t.Errorf("remote baselines not seeded: %+v", remote)
	}
	if linked := f.Skills["linked"]; linked.RemoteHash != hash || len(linked.AgentHashes) != 0 {
		t.Errorf("linked baselines = %+v", linked)
	}
	if local := f.Skills["local"]; local.ComputedHash != hash || local.RemoteHash != "" {
		t.Errorf("local baselines = %+v", local)
	}
	if unresolved := f.Skills["unresolved"]; unresolved.ComputedHash != "" || unresolved.RemoteHash != "" || len(unresolved.AgentHashes) != 0 {
		t.Errorf("unresolved baselines = %+v", unresolved)
	}

	if err := Write(path, f); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var raw struct {
		Version int `json:"version"`
		Skills  map[string]struct {
			RemoteHash  string            `json:"remoteHash"`
			AgentHashes map[string]string `json:"agentHashes"`
		} `json:"skills"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	if raw.Version != 2 || raw.Skills["remote"].RemoteHash != hash || raw.Skills["remote"].AgentHashes["codex"] != hash {
		t.Errorf("v2 write = %s", data)
	}
	if raw.Skills["local"].RemoteHash != "" {
		t.Errorf("local source gained remoteHash: %s", data)
	}
}

// TestLastSelectedAgentsRoundTrip is the regression test for the picker
// memory bug: marshalSorted hand-writes the JSON and must emit
// lastSelectedAgents, or the add picker's saved selection silently
// vanishes on write.
func TestLastSelectedAgentsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".unpx-lock.json")
	in := &File{
		Version:            1,
		Skills:             map[string]Entry{},
		LastSelectedAgents: []string{"crush", "github-copilot"},
	}
	if err := Write(path, in); err != nil {
		t.Fatalf("Write: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte("lastSelectedAgents")) {
		t.Fatalf("written lock missing lastSelectedAgents: %s", data)
	}
	out, err := Read(path)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(out.LastSelectedAgents) != 2 || out.LastSelectedAgents[0] != "crush" {
		t.Errorf("LastSelectedAgents = %v", out.LastSelectedAgents)
	}
}

// TestSortedKeysOnWrite verifies keys serialize in sorted order so committed
// project locks produce minimal diffs.
func TestSortedKeysOnWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "unpx-lock.json")
	in := &File{Version: 1, Skills: map[string]Entry{
		"zeta": {Source: "z/r", SourceType: "github"},
		"mid":  {Source: "m/r", SourceType: "github"},
		"alph": {Source: "a/r", SourceType: "github"},
	}}
	if err := Write(path, in); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	ia := strings.Index(string(data), `"alph"`)
	im := strings.Index(string(data), `"mid"`)
	iz := strings.Index(string(data), `"zeta"`)
	if ia < 0 || ia >= im || im >= iz {
		t.Errorf("keys not sorted in output: alph=%d mid=%d zeta=%d\n%s", ia, im, iz, data)
	}
}

// TestUnknownFieldsIgnored verifies forward compatibility: fields unpx does
// not know are ignored on read rather than failing.
func TestUnknownFieldsIgnored(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "unpx-lock.json")
	writeJSON(t, path, map[string]any{
		"version": 1,
		"skills": map[string]any{
			"s": map[string]any{
				"source":       "o/r",
				"sourceType":   "github",
				"futureField":  map[string]any{"nested": true},
				"anotherField": 42,
			},
		},
		"topLevelFuture": []string{"x"},
	})
	f, err := Read(path)
	if err != nil {
		t.Fatalf("Read with unknown fields: %v", err)
	}
	if f.Skills["s"].Source != "o/r" {
		t.Errorf("known field lost: %+v", f.Skills["s"])
	}
}

// TestUnknownVersionErrors verifies an unknown newer schema version is a hard
// error, never a silent wipe (the spec's migration policy).
func TestUnknownVersionErrors(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "unpx-lock.json")
	writeJSON(t, path, map[string]any{"version": 99, "skills": map[string]any{}})
	_, err := Read(path)
	if err == nil {
		t.Fatal("Read of version 99 must fail")
	}
	if !strings.Contains(err.Error(), "version") {
		t.Errorf("error should name the version: %v", err)
	}
	// The file must be untouched.
	if _, serr := os.Stat(path); serr != nil {
		t.Errorf("lock file must not be wiped: %v", serr)
	}
}

// TestContention verifies a second holder of the same lockfile gets the
// specified "another unpx process is running" behavior rather than blocking.
func TestContention(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "unpx-lock.json")

	release, err := Acquire(path)
	if err != nil {
		t.Fatalf("first Acquire: %v", err)
	}
	defer release()

	_, err = Acquire(path)
	if err == nil {
		t.Fatal("second Acquire must fail while first is held")
	}
	if !strings.Contains(err.Error(), "another unpx process") {
		t.Errorf("contention error should match spec wording, got: %v", err)
	}
	if !errors.Is(err, ErrHeld) {
		t.Errorf("contention error = %v, want ErrHeld", err)
	}

	release()
	release2, err := Acquire(path)
	if err != nil {
		t.Fatalf("Acquire after release: %v", err)
	}
	release2()
}
