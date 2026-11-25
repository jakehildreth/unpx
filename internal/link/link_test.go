// Package link_test exercises link modes on the host platform. Junction
// behavior is covered by the Windows CI runner; on Unix the junction path is
// never taken. Tests never touch real agent directories.
package link

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// makeSkill builds a fake skill directory with a SKILL.md and a nested file.
func makeSkill(t *testing.T, base, name string) string {
	t.Helper()
	dir := filepath.Join(base, name)
	if err := os.MkdirAll(filepath.Join(dir, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("# skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "scripts", "run.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestSymlinkMode verifies a relative symlink from the agent dir to the
// canonical store dir on Unix, and a junction on Windows.
func TestSymlinkMode(t *testing.T) {
	tmp := t.TempDir()
	src := makeSkill(t, tmp, "pdf")
	canonical := filepath.Join(tmp, ".agents", "skills", "pdf")
	agentDir := filepath.Join(tmp, ".claude", "skills", "pdf")

	res, err := Install(src, canonical, agentDir, ModeSymlink)
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if res.Mode != ModeSymlink {
		t.Errorf("Mode = %q, want symlink", res.Mode)
	}

	// Canonical holds a real copy.
	if _, err := os.Stat(filepath.Join(canonical, "SKILL.md")); err != nil {
		t.Errorf("canonical SKILL.md: %v", err)
	}

	// Agent dir is a link (symlink on unix, junction on windows) that
	// resolves to the canonical copy.
	fi, err := os.Lstat(agentDir)
	if err != nil {
		t.Fatalf("agent dir lstat: %v", err)
	}
	if runtime.GOOS == "windows" {
		// Junctions report as symlinks via Lstat on modern Go.
		if fi.Mode()&os.ModeSymlink == 0 {
			t.Errorf("junction should report as symlink, mode=%v", fi.Mode())
		}
	} else {
		if fi.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("agent dir is not a symlink, mode=%v", fi.Mode())
		}
		target, err := os.Readlink(agentDir)
		if err != nil {
			t.Fatal(err)
		}
		if filepath.IsAbs(target) {
			t.Errorf("symlink target %q must be relative", target)
		}
	}
	// The link resolves and serves the files.
	if _, err := os.Stat(filepath.Join(agentDir, "SKILL.md")); err != nil {
		t.Errorf("SKILL.md via link: %v", err)
	}
}

// TestCopyMode verifies copy mode duplicates the tree into the agent dir
// without touching a canonical dir.
func TestCopyMode(t *testing.T) {
	tmp := t.TempDir()
	src := makeSkill(t, tmp, "pdf")
	canonical := filepath.Join(tmp, ".agents", "skills", "pdf")
	agentDir := filepath.Join(tmp, ".claude", "skills", "pdf")

	res, err := Install(src, canonical, agentDir, ModeCopy)
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if res.Mode != ModeCopy {
		t.Errorf("Mode = %q, want copy", res.Mode)
	}

	fi, err := os.Lstat(agentDir)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		t.Error("copy mode must not create a symlink")
	}
	data, err := os.ReadFile(filepath.Join(agentDir, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "# skill\n" {
		t.Errorf("copied content mismatch: %q", data)
	}
	// No canonical copy in copy mode (upstream: copy goes straight to the
	// agent dir).
	if _, err := os.Stat(canonical); !os.IsNotExist(err) {
		t.Errorf("canonical dir must not exist in copy mode")
	}
}

// TestLinkMode verifies link mode symlinks the canonical store entry to the
// original source folder and links the agent dir to the canonical entry.
func TestLinkMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("link mode canonical symlink to source is a posix symlink; covered on unix runners")
	}
	tmp := t.TempDir()
	src := makeSkill(t, tmp, "pdf")
	canonical := filepath.Join(tmp, ".agents", "skills", "pdf")
	agentDir := filepath.Join(tmp, ".claude", "skills", "pdf")

	res, err := Install(src, canonical, agentDir, ModeLink)
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if res.Mode != ModeLink {
		t.Errorf("Mode = %q, want link", res.Mode)
	}

	// Canonical entry is a link back to the source.
	fi, err := os.Lstat(canonical)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("canonical entry is not a symlink")
	}
	// It resolves into the source.
	if _, err := os.Stat(filepath.Join(canonical, "SKILL.md")); err != nil {
		t.Errorf("canonical resolves to source: %v", err)
	}
	// Agent dir links too and resolves.
	if _, err := os.Stat(filepath.Join(agentDir, "SKILL.md")); err != nil {
		t.Errorf("agent dir resolves: %v", err)
	}
}

// TestSourceIsDestination verifies installing a source that is already at
// the agent destination is a no-op (upstream pathsOverlap guard).
func TestSourceIsDestination(t *testing.T) {
	tmp := t.TempDir()
	src := makeSkill(t, filepath.Join(tmp, "skills"), "pdf")
	canonical := filepath.Join(tmp, ".agents", "skills", "pdf")

	res, err := Install(src, canonical, src, ModeSymlink)
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if !res.Skipped {
		t.Error("source == destination must be skipped")
	}
	// Source untouched.
	if _, err := os.Stat(filepath.Join(src, "SKILL.md")); err != nil {
		t.Errorf("source SKILL.md: %v", err)
	}
}

// TestCopySkipsExcludedDirs verifies copy mode skips excluded directories
// (.git, node_modules) but keeps dot-files like .claudelint.
func TestCopySkipsExcludedDirs(t *testing.T) {
	tmp := t.TempDir()
	src := makeSkill(t, tmp, "pdf")
	for _, d := range []string{".git", "node_modules"} {
		if err := os.MkdirAll(filepath.Join(src, d), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(src, d, "x"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(src, ".claudelint"), []byte("cfg"), 0o644); err != nil {
		t.Fatal(err)
	}

	agentDir := filepath.Join(tmp, ".claude", "skills", "pdf")
	if _, err := Install(src, filepath.Join(tmp, ".agents", "skills", "pdf"), agentDir, ModeCopy); err != nil {
		t.Fatalf("Install: %v", err)
	}
	for _, d := range []string{".git", "node_modules"} {
		if _, err := os.Stat(filepath.Join(agentDir, d)); !os.IsNotExist(err) {
			t.Errorf("%s must not be copied", d)
		}
	}
	if _, err := os.Stat(filepath.Join(agentDir, ".claudelint")); err != nil {
		t.Errorf("dot-file .claudelint must be copied: %v", err)
	}
}

// TestSymlinkRelativeTarget verifies the symlink target is a relative path
// that resolves correctly from the link's directory.
func TestSymlinkRelativeTarget(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("junctions use absolute targets by design")
	}
	tmp := t.TempDir()
	src := makeSkill(t, tmp, "pdf")
	canonical := filepath.Join(tmp, ".agents", "skills", "pdf")
	agentDir := filepath.Join(tmp, ".claude", "skills", "pdf")

	if _, err := Install(src, canonical, agentDir, ModeSymlink); err != nil {
		t.Fatalf("Install: %v", err)
	}
	target, err := os.Readlink(agentDir)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.IsAbs(target) {
		t.Fatalf("target must be relative, got %q", target)
	}
	resolved := filepath.Clean(filepath.Join(filepath.Dir(agentDir), target))
	if !strings.HasSuffix(resolved, filepath.Join(".agents", "skills", "pdf")) {
		t.Errorf("resolved target %q does not point at canonical dir", resolved)
	}
}
