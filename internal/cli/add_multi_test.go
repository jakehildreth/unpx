// add_multi_test.go covers multi-skill sources: discovery, selection via
// -s, and the link-mode install of a skill whose parent dir is the source
// (regression: the copy fallback once recursed into the store path inside
// the copied tree).
package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// setupMultiSkillSource builds a dir holding two skills in subdirs.
func setupMultiSkillSource(t *testing.T) string {
	t.Helper()
	src := t.TempDir()
	for _, n := range []string{"alpha-skill", "beta-skill"} {
		d := filepath.Join(src, n)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		md := "---\nname: " + n + "\ndescription: t\n---\n\n# " + n + "\n"
		if err := os.WriteFile(filepath.Join(d, "SKILL.md"), []byte(md), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return src
}

// TestAddMultiSkillWithYes verifies -y installs every discovered skill and
// terminates (no recursion into the store inside the copied tree).
func TestAddMultiSkillWithYes(t *testing.T) {
	src := setupMultiSkillSource(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // Windows: os.UserHomeDir prefers USERPROFILE
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "xdg"))
	proj := t.TempDir()
	chdir(t, proj)

	var out, errOut bytes.Buffer
	code := Main([]string{"add", "-g", "-y", "-a", "claude-code", src}, &out, &errOut)
	if code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	for _, n := range []string{"alpha-skill", "beta-skill"} {
		if _, err := os.Stat(filepath.Join(home, ".agents", "skills", n, "SKILL.md")); err != nil {
			t.Errorf("%s not installed: %v", n, err)
		}
	}
	if !strings.Contains(out.String(), "alpha-skill") || !strings.Contains(out.String(), "beta-skill") {
		t.Errorf("output missing installs: %q", out.String())
	}
}

// TestAddMultiSkillSelectFlag verifies -s picks one skill from a
// multi-skill source and skips the rest.
func TestAddMultiSkillSelectFlag(t *testing.T) {
	src := setupMultiSkillSource(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // Windows: os.UserHomeDir prefers USERPROFILE
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "xdg"))
	proj := t.TempDir()
	chdir(t, proj)

	var out, errOut bytes.Buffer
	code := Main([]string{"add", "-g", "-y", "-a", "claude-code", "-s", "beta-skill", src}, &out, &errOut)
	if code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	if _, err := os.Stat(filepath.Join(home, ".agents", "skills", "beta-skill", "SKILL.md")); err != nil {
		t.Errorf("beta-skill not installed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".agents", "skills", "alpha-skill")); !os.IsNotExist(err) {
		t.Errorf("alpha-skill should not be installed (err = %v)", err)
	}
}

// TestAddDuplicateSkillNameUsesFirstDiscoveryCopy verifies explicit selection
// and install-all consume the same first-name-wins discovery result.
func TestAddDuplicateSkillNameUsesFirstDiscoveryCopy(t *testing.T) {
	for _, tt := range []struct {
		name string
		args []string
	}{
		{name: "explicit selection", args: []string{"-s", "shared"}},
		{name: "install all"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			src := t.TempDir()
			writeDiscoverySkill(t, src, "skills/priority", "shared")
			writeDiscoverySkill(t, src, ".agents/skills/agent", "shared")
			if err := os.WriteFile(filepath.Join(src, "skills", "priority", "marker.txt"), []byte("priority"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(src, ".agents", "skills", "agent", "marker.txt"), []byte("agent"), 0o644); err != nil {
				t.Fatal(err)
			}

			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			t.Setenv("XDG_STATE_HOME", filepath.Join(home, "xdg"))
			chdir(t, t.TempDir())

			args := []string{"add", "-g", "-y", "-a", "claude-code"}
			args = append(args, tt.args...)
			args = append(args, src)
			var out, errOut bytes.Buffer
			if code := Main(args, &out, &errOut); code != ExitOK {
				t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
			}
			marker, err := os.ReadFile(filepath.Join(home, ".agents", "skills", "shared", "marker.txt"))
			if err != nil {
				t.Fatalf("read installed marker: %v", err)
			}
			if string(marker) != "priority" {
				t.Fatalf("installed physical copy = %q, want priority", marker)
			}
		})
	}
}

// TestAddMultiSkillUnknownSelect verifies -s with a missing name errors.
func TestAddMultiSkillUnknownSelect(t *testing.T) {
	src := setupMultiSkillSource(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // Windows: os.UserHomeDir prefers USERPROFILE
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "xdg"))
	proj := t.TempDir()
	chdir(t, proj)

	var out, errOut bytes.Buffer
	code := Main([]string{"add", "-g", "-y", "-s", "nope", src}, &out, &errOut)
	if code != ExitError {
		t.Fatalf("exit = %d, want 1", code)
	}
	if !strings.Contains(errOut.String(), "nope") {
		t.Errorf("error should name the missing skill: %q", errOut.String())
	}
}

// TestAddMultiSkillNested verifies discovery at any depth: the ponytail
// layout (skills/<name>/SKILL.md) must find all skills, not stop at one
// level.
func TestAddMultiSkillNested(t *testing.T) {
	src := t.TempDir()
	for _, n := range []string{"one", "two"} {
		d := filepath.Join(src, "skills", n)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		md := "---\nname: " + n + "\ndescription: t\n---\n\n# " + n + "\n"
		if err := os.WriteFile(filepath.Join(d, "SKILL.md"), []byte(md), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // Windows: os.UserHomeDir prefers USERPROFILE
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "xdg"))
	proj := t.TempDir()
	chdir(t, proj)

	var out, errOut bytes.Buffer
	code := Main([]string{"add", "-g", "-y", "-a", "claude-code", src}, &out, &errOut)
	if code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	for _, n := range []string{"one", "two"} {
		if _, err := os.Stat(filepath.Join(home, ".agents", "skills", n, "SKILL.md")); err != nil {
			t.Errorf("%s not installed: %v", n, err)
		}
	}
}
