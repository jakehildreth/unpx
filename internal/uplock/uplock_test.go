// Package uplock_test exercises the read-only upstream lock readers against
// fixtures copied from the reference commit (gen/testdata).
package uplock

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixture(t *testing.T, name string) string {
	t.Helper()
	p := filepath.Join("..", "..", "gen", "testdata", name)
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("fixture %s: %v", name, err)
	}
	return p
}

// TestReadGlobalV3 verifies the upstream global lock (schema v3) parses,
// including entries with rename, installMode, local sources, and unknown
// future fields.
func TestReadGlobalV3(t *testing.T) {
	f, err := ReadGlobal(fixture(t, "global-v3.skill-lock.json"))
	if err != nil {
		t.Fatalf("ReadGlobal: %v", err)
	}
	if f.Version != 3 {
		t.Errorf("Version = %d, want 3", f.Version)
	}
	if len(f.Skills) != 3 {
		t.Fatalf("len(Skills) = %d, want 3", len(f.Skills))
	}

	fd := f.Skills["frontend-design"]
	if fd.Source != "vercel-labs/skills" || fd.SourceType != "github" {
		t.Errorf("frontend-design source: %+v", fd)
	}
	if fd.SkillFolderHash == "" || fd.InstalledAt == "" || fd.UpdatedAt == "" {
		t.Errorf("frontend-design missing rich fields: %+v", fd)
	}

	rn := f.Skills["renamed-skill"]
	if rn.SkillName != "pdf" {
		t.Errorf("renamed-skill.SkillName = %q, want pdf", rn.SkillName)
	}
	if rn.InstallMode != "copy" {
		t.Errorf("renamed-skill.InstallMode = %q, want copy", rn.InstallMode)
	}

	// Unknown future fields must not fail the read.
	if _, ok := f.Skills["local-skill"]; !ok {
		t.Error("local-skill entry missing")
	}
}

// TestReadProjectV2 verifies the upstream project lock (schema v2) parses
// natively, including an empty migrated hash and a wellKnownDigest field.
func TestReadProjectV2(t *testing.T) {
	f, err := ReadProject(fixture(t, "project-v2.skills-lock.json"))
	if err != nil {
		t.Fatalf("ReadProject: %v", err)
	}
	if f.Version != 2 {
		t.Errorf("Version = %d, want 2", f.Version)
	}
	if len(f.Skills) != 4 {
		t.Fatalf("len(Skills) = %d, want 4", len(f.Skills))
	}
	pdf := f.Skills["pdf"]
	if pdf.Commit == "" || pdf.SkillPath == "" {
		t.Errorf("pdf missing commit/skillPath: %+v", pdf)
	}
	empty := f.Skills["migrated-empty-hash"]
	if empty.ComputedHash != "" {
		t.Errorf("migrated-empty-hash.ComputedHash = %q, want empty", empty.ComputedHash)
	}
	fut := f.Skills["with-future-field"]
	if fut.WellKnownDigest == "" {
		t.Errorf("with-future-field.WellKnownDigest empty: %+v", fut)
	}
}

// TestReadProjectV1 verifies a v1 project lock is accepted and surfaced with
// its original version so callers can run the in-memory migration view.
func TestReadProjectV1(t *testing.T) {
	f, err := ReadProject(fixture(t, "project-v1.skills-lock.json"))
	if err != nil {
		t.Fatalf("ReadProject v1: %v", err)
	}
	if f.Version != 1 {
		t.Errorf("Version = %d, want 1 (pre-migration)", f.Version)
	}
	if len(f.Skills) != 2 {
		t.Fatalf("len(Skills) = %d, want 2", len(f.Skills))
	}
	if f.Skills["pdf"].ComputedHash == "" {
		t.Error("v1 pdf.ComputedHash should carry the legacy hash")
	}
}

// TestUnknownVersionErrors verifies an unknown upstream schema version is a
// clear error, never silently swallowed (SPEC.md M6 import rule).
func TestUnknownVersionErrors(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, ".skill-lock.json")
	if err := os.WriteFile(p, []byte(`{"version": 99, "skills": {}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := ReadGlobal(p)
	if err == nil {
		t.Fatal("ReadGlobal of version 99 must fail")
	}
	if !strings.Contains(err.Error(), "version") {
		t.Errorf("error should name the version: %v", err)
	}
}

// TestMissingFileIsEmpty verifies a missing lock reads as an empty structure,
// matching upstream's "returns an empty lock file structure if the file
// doesn't exist".
func TestMissingFileIsEmpty(t *testing.T) {
	f, err := ReadGlobal(filepath.Join(t.TempDir(), "nope.json"))
	if err != nil {
		t.Fatalf("ReadGlobal missing file: %v", err)
	}
	if len(f.Skills) != 0 {
		t.Errorf("missing file should yield empty skills, got %d", len(f.Skills))
	}
}
