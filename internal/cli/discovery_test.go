package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func writeDiscoverySkill(t *testing.T, root, dir, name string) {
	t.Helper()
	skillDir := filepath.Join(root, filepath.FromSlash(dir))
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := "---\nname: " + name + "\ndescription: discovery test\n---\n"
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeNamelessDiscoverySkill(t *testing.T, root, dir string) {
	t.Helper()
	skillDir := filepath.Join(root, filepath.FromSlash(dir))
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := "---\ndescription: discovery test\n---\n"
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func relativeSkillDirs(t *testing.T, root string, dirs []string) []string {
	t.Helper()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	relative := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		rel, err := filepath.Rel(root, dir)
		if err != nil {
			t.Fatal(err)
		}
		relative = append(relative, filepath.ToSlash(rel))
	}
	return relative
}

func TestDiscoverSkillDirs(t *testing.T) {
	tests := []struct {
		name      string
		fullDepth bool
		setup     func(t *testing.T, root string)
		want      []string
	}{
		{
			name: "priority order and container depth",
			setup: func(t *testing.T, root string) {
				writeDiscoverySkill(t, root, "root-skill", "root-skill")
				writeDiscoverySkill(t, root, "skills/standard-skill", "standard-skill")
				writeDiscoverySkill(t, root, ".agents/skills/agent-skill", "agent-skill")
				writeDiscoverySkill(t, root, ".claude/skills/claude-skill", "claude-skill")
				writeDiscoverySkill(t, root, "skills/one/two/three/deep-skill", "deep-skill")
				writeDiscoverySkill(t, root, "fallback-only/fallback-skill", "fallback-skill")
			},
			want: []string{
				"root-skill",
				"skills/standard-skill",
				".agents/skills/agent-skill",
				".claude/skills/claude-skill",
			},
		},
		{
			name: "duplicate names use first priority copy",
			setup: func(t *testing.T, root string) {
				writeDiscoverySkill(t, root, "root-skill", "shared")
				writeDiscoverySkill(t, root, "skills/standard-skill", "shared")
				writeDiscoverySkill(t, root, "skills/unique-skill", "unique")
				writeDiscoverySkill(t, root, ".agents/skills/agent-skill", "shared")
			},
			want: []string{"root-skill", "skills/unique-skill"},
		},
		{
			name: "fallback duplicate names are deterministic",
			setup: func(t *testing.T, root string) {
				writeDiscoverySkill(t, root, "z-last/shared", "shared")
				writeDiscoverySkill(t, root, "a-first/shared", "shared")
				writeDiscoverySkill(t, root, "middle/unique", "unique")
			},
			want: []string{"a-first/shared", "middle/unique"},
		},
		{
			name: "fallback keeps nameless skills with shared basenames",
			setup: func(t *testing.T, root string) {
				writeNamelessDiscoverySkill(t, root, "a/shared")
				writeNamelessDiscoverySkill(t, root, "b/shared")
			},
			want: []string{"a/shared", "b/shared"},
		},
		{
			name: "root skill short circuits priority search",
			setup: func(t *testing.T, root string) {
				writeDiscoverySkill(t, root, ".", "root")
				writeDiscoverySkill(t, root, "skills/nested", "nested")
			},
			want: []string{"."},
		},
		{
			name: "fallback is deterministic and skips git",
			setup: func(t *testing.T, root string) {
				writeDiscoverySkill(t, root, "z-last/nested/skill", "z-last")
				writeDiscoverySkill(t, root, "a-first/skill", "a-first")
				writeDiscoverySkill(t, root, ".git/hidden-skill", "hidden")
			},
			want: []string{"a-first/skill", "z-last/nested/skill"},
		},
		{
			name:      "full depth resolves priority directory casing",
			fullDepth: true,
			setup: func(t *testing.T, root string) {
				writeDiscoverySkill(t, root, ".", "root")
				writeDiscoverySkill(t, root, "Skills/one", "one")
				writeDiscoverySkill(t, root, "aaa/fallback", "fallback")
			},
			want: []string{".", "Skills/one", "aaa/fallback"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			tt.setup(t, root)
			got := relativeSkillDirs(t, root, discoverSkillDirsWithFullDepth(root, tt.fullDepth))
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("discoverSkillDirsWithFullDepth() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestAddExplicitSkillRetriesFullDepth(t *testing.T) {
	root := t.TempDir()
	writeDiscoverySkill(t, root, "skills/shallow", "shallow")
	writeDiscoverySkill(t, root, "nested/deeper/deep", "deep")

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "xdg"))
	chdir(t, t.TempDir())

	var out, errOut bytes.Buffer
	code := Main([]string{"add", "-g", "-y", "-a", "claude-code", "-s", "deep", root}, &out, &errOut)
	if code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	if _, err := os.Stat(filepath.Join(home, ".agents", "skills", "deep", "SKILL.md")); err != nil {
		t.Fatalf("deep skill not installed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".agents", "skills", "shallow")); !os.IsNotExist(err) {
		t.Fatalf("shallow skill should not be installed (err = %v)", err)
	}
}

func TestAddSymlinkedLocalSource(t *testing.T) {
	for _, tt := range []struct {
		name     string
		copy     bool
		wantMode string
	}{
		{name: "default link", wantMode: "link"},
		{name: "copy", copy: true, wantMode: "copy"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			realRoot := t.TempDir()
			writeDiscoverySkill(t, realRoot, ".", "pdf")
			linkedRoot := filepath.Join(t.TempDir(), "linked-source")
			if err := os.Symlink(realRoot, linkedRoot); err != nil {
				t.Skipf("directory symlinks unavailable: %v", err)
			}

			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			t.Setenv("XDG_STATE_HOME", filepath.Join(home, "xdg"))
			chdir(t, t.TempDir())

			args := []string{"add", "-g", "-y", "-a", "claude-code"}
			if tt.copy {
				args = append(args, "--copy")
			}
			args = append(args, linkedRoot)
			var out, errOut bytes.Buffer
			if code := Main(args, &out, &errOut); code != ExitOK {
				t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
			}
			if _, err := os.Stat(filepath.Join(home, ".agents", "skills", "pdf", "SKILL.md")); err != nil {
				t.Fatalf("installed SKILL.md: %v", err)
			}

			lk, err := lockReadForTest(filepath.Join(home, "xdg", "unpx", ".unpx-lock.json"))
			if err != nil {
				t.Fatalf("read lock: %v", err)
			}
			entry, ok := lk.Skills["pdf"]
			if !ok {
				t.Fatal("lock entry for pdf not written")
			}
			if string(entry.Mode) != tt.wantMode {
				t.Errorf("lock mode = %q, want %q", entry.Mode, tt.wantMode)
			}
			if entry.ComputedHash == "" {
				t.Error("lock computedHash is empty")
			}
		})
	}
}

func TestAddRejectsOutOfRootPrioritySymlink(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	writeDiscoverySkill(t, outside, "external", "external")
	if err := os.Symlink(outside, filepath.Join(root, "skills")); err != nil {
		t.Skipf("directory symlinks unavailable: %v", err)
	}

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "xdg"))
	chdir(t, t.TempDir())

	var out, errOut bytes.Buffer
	code := Main([]string{"add", "-g", "-y", "-a", "claude-code", root}, &out, &errOut)
	if code != ExitError {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, ExitError, errOut.String())
	}
	if !strings.Contains(errOut.String(), "no SKILL.md found") {
		t.Fatalf("stderr = %q, want no-skill error", errOut.String())
	}
	if _, err := os.Stat(filepath.Join(home, ".agents", "skills", "external")); !os.IsNotExist(err) {
		t.Fatalf("external skill should not be installed (err = %v)", err)
	}
}

func TestDiscoverSkillDirsRejectsOutOfRootSkillFile(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	writeDiscoverySkill(t, outside, ".", "external")
	linkedDir := filepath.Join(root, "skills", "linked")
	if err := os.MkdirAll(linkedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "SKILL.md"), filepath.Join(linkedDir, "SKILL.md")); err != nil {
		t.Skipf("file symlinks unavailable: %v", err)
	}

	if got := discoverSkillDirs(root); len(got) != 0 {
		t.Fatalf("discoverSkillDirs() = %v, want no out-of-root skills", got)
	}
}

func TestDiscoverSkillDirsBlockedSkillRemainsLeaf(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	writeDiscoverySkill(t, root, "skills/ok", "ok")
	writeDiscoverySkill(t, root, "skills/blocked/nested", "nested")
	writeDiscoverySkill(t, outside, ".", "external")
	if err := os.Symlink(
		filepath.Join(outside, "SKILL.md"),
		filepath.Join(root, "skills", "blocked", "SKILL.md"),
	); err != nil {
		t.Skipf("file symlinks unavailable: %v", err)
	}

	got := relativeSkillDirs(t, root, discoverSkillDirs(root))
	want := []string{"skills/ok"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("discoverSkillDirs() = %v, want %v", got, want)
	}
}
