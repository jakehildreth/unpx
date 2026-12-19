package agents

import (
	"regexp"
	"sort"
	"strings"
	"testing"
)

// TestTableRequiredEntries verifies the upstream pseudo-entry and local
// addition survive regeneration as upstream agents are added and removed.
func TestTableRequiredEntries(t *testing.T) {
	for _, key := range []string{"universal", "omp"} {
		if _, ok := Table[key]; !ok {
			t.Errorf("Table does not contain required entry %q", key)
		}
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

// TestLegacyProjectDirs verifies regenerated legacy directories remain sorted,
// unique, and exclude the separately handled root skills directory.
func TestLegacyProjectDirs(t *testing.T) {
	if !sort.StringsAreSorted(LegacyProjectSkillDirs) {
		t.Error("LegacyProjectSkillDirs is not sorted")
	}
	seen := map[string]bool{}
	for _, dir := range LegacyProjectSkillDirs {
		if dir == "" || dir == "skills" {
			t.Errorf("LegacyProjectSkillDirs contains invalid directory %q", dir)
		}
		if seen[dir] {
			t.Errorf("LegacyProjectSkillDirs contains duplicate %q", dir)
		}
		seen[dir] = true
	}
}
