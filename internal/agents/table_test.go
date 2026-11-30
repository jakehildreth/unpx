package agents

import (
	"regexp"
	"strings"
	"testing"
)

// TestTableComplete verifies the generated table holds all 79 upstream entries
// from vendored agents.ts @ 57217cf (including the "universal" pseudo-entry),
// plus the local "omp" addition.
func TestTableComplete(t *testing.T) {
	if got, want := len(Table), 80; got != want {
		t.Fatalf("len(Table) = %d, want %d (upstream agents.ts entries incl. universal, plus local omp)", got, want)
	}
}

// TestTableFieldsPopulated verifies every entry carries the upstream-required
// fields: name matching its key, display name, project skills dir, and a
// detection descriptor.
func TestTableFieldsPopulated(t *testing.T) {
	for key, a := range Table {
		if a.Name != key {
			t.Errorf("Table[%q].Name = %q, must equal its key", key, a.Name)
		}
		if a.DisplayName == "" {
			t.Errorf("Table[%q].DisplayName is empty", key)
		}
		if a.SkillsDir == "" {
			t.Errorf("Table[%q].SkillsDir is empty", key)
		}
		if a.Detect.Kind == "" {
			t.Errorf("Table[%q].Detect.Kind is empty", key)
		}
	}
}

// TestGlobalSkillsDirTemplates verifies global path templates use only known
// tokens so runtime resolution never silently misplaces installs.
func TestGlobalSkillsDirTemplates(t *testing.T) {
	const universal = "universal"
	for key, a := range Table {
		if key == universal {
			continue // universal's global dir is configHome-derived
		}
		if a.GlobalSkillsDir == "" {
			continue // agent does not support global installs
		}
		tpl := a.GlobalSkillsDir
		// Strip simple tokens first ({home}, {configHome}, {env:VAR|default}),
		// then the pickExisting form which embeds simple tokens.
		re := regexp.MustCompile(`\{env:[^}|]+\|[^}]+\}|\{[a-zA-Z]+\}`)
		stripped := re.ReplaceAllString(tpl, "")
		rePick := regexp.MustCompile(`\{pickExisting:[^}]+\}`)
		stripped = rePick.ReplaceAllString(stripped, "")
		if strings.ContainsAny(stripped, "{}") {
			t.Errorf("Table[%q].GlobalSkillsDir %q contains unresolved token syntax", key, tpl)
		}
	}
}

// TestLegacyProjectDirs verifies the legacy agent project skill dirs from
// upstream agents.ts are present and sorted.
func TestLegacyProjectDirs(t *testing.T) {
	want := []string{
		".cline/skills", ".codex/skills", ".factory/skills", ".github/skills",
		".kilo/skills", ".kilocode/skills", ".opencode/skills", ".pi/skills",
	}
	if len(LegacyProjectSkillDirs) != len(want) {
		t.Fatalf("len(LegacyProjectSkillDirs) = %d, want %d", len(LegacyProjectSkillDirs), len(want))
	}
	for i, dir := range want {
		if LegacyProjectSkillDirs[i] != dir {
			t.Errorf("LegacyProjectSkillDirs[%d] = %q, want %q", i, LegacyProjectSkillDirs[i], dir)
		}
	}
}
