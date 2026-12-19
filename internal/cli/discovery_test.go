package cli

import (
	"os"
	"path/filepath"
	"reflect"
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

func relativeSkillDirs(t *testing.T, root string, dirs []string) []string {
	t.Helper()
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

func TestDiscoverSkillDirsPriorityOrderAndContainerDepth(t *testing.T) {
	root := t.TempDir()
	writeDiscoverySkill(t, root, "root-skill", "root-skill")
	writeDiscoverySkill(t, root, "skills/standard-skill", "standard-skill")
	writeDiscoverySkill(t, root, ".agents/skills/agent-skill", "agent-skill")
	writeDiscoverySkill(t, root, ".claude/skills/claude-skill", "claude-skill")
	writeDiscoverySkill(t, root, "skills/one/two/three/deep-skill", "deep-skill")
	writeDiscoverySkill(t, root, "fallback-only/fallback-skill", "fallback-skill")

	got := relativeSkillDirs(t, root, discoverSkillDirs(root))
	want := []string{
		"root-skill",
		"skills/standard-skill",
		".agents/skills/agent-skill",
		".claude/skills/claude-skill",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("discoverSkillDirs() = %v, want %v", got, want)
	}
}

func TestDiscoverSkillDirsRootSkillShortCircuitsPrioritySearch(t *testing.T) {
	root := t.TempDir()
	writeDiscoverySkill(t, root, ".", "root")
	writeDiscoverySkill(t, root, "skills/nested", "nested")

	got := relativeSkillDirs(t, root, discoverSkillDirs(root))
	want := []string{"."}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("discoverSkillDirs() = %v, want %v", got, want)
	}
}

func TestDiscoverSkillDirsFallbackIsDeterministicAndSkipsGit(t *testing.T) {
	root := t.TempDir()
	writeDiscoverySkill(t, root, "z-last/nested/skill", "z-last")
	writeDiscoverySkill(t, root, "a-first/skill", "a-first")
	writeDiscoverySkill(t, root, ".git/hidden-skill", "hidden")

	got := relativeSkillDirs(t, root, discoverSkillDirs(root))
	want := []string{"a-first/skill", "z-last/nested/skill"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("discoverSkillDirs() = %v, want %v", got, want)
	}
}
