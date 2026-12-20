// m6_test.go covers import: entries copy from the upstream locks into the
// unpx lock, no skill files move, upstream files are never written, a second
// import is a no-op, and an unknown upstream schema version is a clear error
// (SPEC.md M6).
package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fixtureSrc resolves a gen/testdata fixture relative to the package dir.
// Read fixtures before chdir.
func fixtureSrc(t *testing.T, name string) string {
	t.Helper()
	p := filepath.Join("..", "..", "gen", "testdata", name)
	if _, err := os.Stat(p); err != nil {
		t.Fatal(err)
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		t.Fatal(err)
	}
	return abs
}

// chdir runs the rest of the test in dir.
func chdir(t *testing.T, dir string) {
	t.Helper()
	orig, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(orig) })
}

// copyFile copies src to dst.
func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// isolateGlobal pins HOME and XDG_STATE_HOME to a temp dir so import's
// global scope never touches the real global lock (a running unpx holds its
// lockfile; tests must not contend with real state).
func isolateGlobal(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // Windows: os.UserHomeDir prefers USERPROFILE
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "xdg"))
}

// TestImportProjectV2 verifies a project v2 fixture imports into the unpx
// project lock.
func TestImportProjectV2(t *testing.T) {
	isolateGlobal(t)
	fix := fixtureSrc(t, "project-v2.skills-lock.json")
	proj := t.TempDir()
	chdir(t, proj)
	up := filepath.Join(proj, "skills-lock.json")
	copyFile(t, fix, up)
	before, err := os.ReadFile(up)
	if err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	code := Main([]string{"import", "-y"}, &out, &errOut)
	if code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}

	lk, err := lockReadForTest(filepath.Join(proj, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := lk.Skills["pdf"]
	if !ok {
		t.Fatalf("pdf not imported; lock has %v", lk.Skills)
	}
	if entry.Source != "vercel-labs/skills" || entry.SourceType != "github" {
		t.Errorf("entry = %+v", entry)
	}
	if entry.ComputedHash != "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" {
		t.Errorf("computedHash = %q", entry.ComputedHash)
	}
	if entry.SkillPath != "skills/pdf/SKILL.md" {
		t.Errorf("skillPath = %q", entry.SkillPath)
	}

	// Upstream file untouched.
	after, err := os.ReadFile(up)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Error("upstream lock modified")
	}
}

// TestImportProjectV1 verifies the v1 fixture imports (in-memory migration
// view per uplock.ReadProject).
func TestImportProjectV1(t *testing.T) {
	isolateGlobal(t)
	fix := fixtureSrc(t, "project-v1.skills-lock.json")
	proj := t.TempDir()
	chdir(t, proj)
	copyFile(t, fix, filepath.Join(proj, "skills-lock.json"))

	var out, errOut bytes.Buffer
	code := Main([]string{"import", "-y"}, &out, &errOut)
	if code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	lk, err := lockReadForTest(filepath.Join(proj, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := lk.Skills["pdf"]; !ok {
		t.Errorf("pdf not imported from v1 fixture")
	}
	if e, ok := lk.Skills["local-tool"]; !ok || e.Mode != "link" {
		t.Errorf("local source must import as mode=link, got %+v", e)
	}
}

// TestImportGlobalV3 verifies the global v3 fixture imports into the unpx
// global lock.
func TestImportGlobalV3(t *testing.T) {
	fix := fixtureSrc(t, "global-v3.skill-lock.json")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // Windows: os.UserHomeDir prefers USERPROFILE
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "xdg"))

	upDir := filepath.Join(home, "xdg", "skills")
	if err := os.MkdirAll(upDir, 0o755); err != nil {
		t.Fatal(err)
	}
	copyFile(t, fix, filepath.Join(upDir, ".skill-lock.json"))

	// Run outside any project so project scope is empty.
	proj := t.TempDir()
	chdir(t, proj)

	var out, errOut bytes.Buffer
	code := Main([]string{"import", "-y", "-g"}, &out, &errOut)
	if code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}

	glk, err := lockReadForTest(filepath.Join(home, "xdg", "unpx", ".unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := glk.Skills["frontend-design"]
	if !ok {
		t.Fatalf("frontend-design not imported; lock has %v", glk.Skills)
	}
	if entry.Commit != "57217cf0000000000000000000000000000000" {
		t.Errorf("commit = %q", entry.Commit)
	}
}

// TestImportIdempotent verifies a second import changes nothing.
func TestImportIdempotent(t *testing.T) {
	isolateGlobal(t)
	fix := fixtureSrc(t, "project-v2.skills-lock.json")
	proj := t.TempDir()
	chdir(t, proj)
	copyFile(t, fix, filepath.Join(proj, "skills-lock.json"))

	var out, errOut bytes.Buffer
	if code := Main([]string{"import", "-y"}, &out, &errOut); code != ExitOK {
		t.Fatalf("first import: exit = %d", code)
	}
	first, err := os.ReadFile(filepath.Join(proj, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}

	out.Reset()
	code := Main([]string{"import", "-y"}, &out, &errOut)
	if code != ExitOK {
		t.Fatalf("second import: exit = %d, stderr = %q", code, errOut.String())
	}
	second, err := os.ReadFile(filepath.Join(proj, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Errorf("second import changed the lock:\nfirst:  %s\nsecond: %s", first, second)
	}
}

// TestImportKeepsUnpxEntries verifies import never deletes skills the unpx
// lock already owns (add-installed entries survive).
func TestImportKeepsUnpxEntries(t *testing.T) {
	isolateGlobal(t)
	fix := fixtureSrc(t, "project-v2.skills-lock.json")
	proj := t.TempDir()
	chdir(t, proj)
	copyFile(t, fix, filepath.Join(proj, "skills-lock.json"))

	existing := `{"version":1,"skills":{"mine":{"source":"owner/repo","sourceType":"github","computedHash":"abc","mode":"symlink"}}}`
	if err := os.WriteFile(filepath.Join(proj, "unpx-lock.json"), []byte(existing), 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	code := Main([]string{"import", "-y"}, &out, &errOut)
	if code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	lk, err := lockReadForTest(filepath.Join(proj, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := lk.Skills["mine"]; !ok {
		t.Error("import dropped an existing unpx entry")
	}
	if _, ok := lk.Skills["pdf"]; !ok {
		t.Error("import missed the upstream entry")
	}
}

// TestImportUnknownVersion verifies an unknown upstream schema version is a
// clear error, never silent.
func TestImportUnknownVersion(t *testing.T) {
	isolateGlobal(t)
	proj := t.TempDir()
	chdir(t, proj)
	if err := os.WriteFile(filepath.Join(proj, "skills-lock.json"), []byte(`{"version":99,"skills":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	code := Main([]string{"import", "-y"}, &out, &errOut)
	if code != ExitError {
		t.Fatalf("exit = %d, want 1", code)
	}
	if !strings.Contains(errOut.String(), "99") {
		t.Errorf("error should name the unknown version: %q", errOut.String())
	}
}
