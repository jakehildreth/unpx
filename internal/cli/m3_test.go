// m3_test.go covers remove, list, and init: flag parsing, ownership
// semantics (only unpx-owned entries are touched), and output shapes.
// Tests never touch real agent directories or locks.
package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// setupProjectWithSkill builds a temp project with one unpx-installed skill
// in the lock and on disk, plus an upstream skills-lock.json for list tests.
func setupProjectWithSkill(t *testing.T) (proj string) {
	t.Helper()
	proj = t.TempDir()

	// Disk: store copy + agent link (plain dir is fine on all platforms for
	// remove/list; link behavior is covered in internal/link tests).
	store := filepath.Join(proj, ".agents", "skills", "pdf")
	if err := os.MkdirAll(store, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store, "SKILL.md"), []byte(testSkillMD), 0o644); err != nil {
		t.Fatal(err)
	}
	agentDir := filepath.Join(proj, ".claude", "skills", "pdf")
	if err := os.MkdirAll(agentDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, "SKILL.md"), []byte(testSkillMD), 0o644); err != nil {
		t.Fatal(err)
	}

	// unpx lock.
	lk := `{"version":1,"skills":{"pdf":{"source":"owner/repo","sourceType":"github","computedHash":"abc","agents":["claude-code"],"mode":"symlink"}}}`
	if err := os.WriteFile(filepath.Join(proj, "unpx-lock.json"), []byte(lk), 0o644); err != nil {
		t.Fatal(err)
	}

	// Upstream project lock with one npx-managed skill.
	up := `{"version":2,"skills":{"web-design":{"source":"vercel-labs/skills","sourceType":"github","computedHash":"def"}}}`
	if err := os.WriteFile(filepath.Join(proj, "skills-lock.json"), []byte(up), 0o644); err != nil {
		t.Fatal(err)
	}
	// Upstream skill on disk.
	upStore := filepath.Join(proj, ".agents", "skills", "web-design")
	if err := os.MkdirAll(upStore, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(upStore, "SKILL.md"), []byte("---\nname: web-design\ndescription: Web design\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	origWd, _ := os.Getwd()
	if err := os.Chdir(proj); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWd) })
	return proj
}

// TestParseRemoveArgs covers remove flag parsing.
func TestParseRemoveArgs(t *testing.T) {
	tests := []struct {
		name    string
		argv    []string
		check   func(t *testing.T, o *removeOptions)
		wantErr string
	}{
		{
			name: "positional names", argv: []string{"pdf", "web"},
			check: func(t *testing.T, o *removeOptions) {
				if len(o.names) != 2 {
					t.Errorf("names = %v", o.names)
				}
			},
		},
		{name: "global", argv: []string{"-g", "pdf"}, check: func(t *testing.T, o *removeOptions) {
			if !o.global {
				t.Error("global not set")
			}
		}},
		{name: "yes", argv: []string{"-y", "pdf"}, check: func(t *testing.T, o *removeOptions) {
			if !o.yes {
				t.Error("yes not set")
			}
		}},
		{name: "all", argv: []string{"--all"}, check: func(t *testing.T, o *removeOptions) {
			if !o.all {
				t.Error("all not set")
			}
		}},
		{name: "star is all", argv: []string{"*"}, check: func(t *testing.T, o *removeOptions) {
			if !o.all || len(o.names) != 0 {
				t.Errorf("all=%v names=%v", o.all, o.names)
			}
		}},
		{name: "skill flag", argv: []string{"-s", "pdf"}, check: func(t *testing.T, o *removeOptions) {
			if len(o.names) != 1 || o.names[0] != "pdf" {
				t.Errorf("names = %v", o.names)
			}
		}},
		{name: "agent flag", argv: []string{"-a", "codex", "pdf"}, check: func(t *testing.T, o *removeOptions) {
			if len(o.agent) != 1 {
				t.Errorf("agent = %v", o.agent)
			}
		}},
		{name: "all with name refused", argv: []string{"--all", "pdf"}, wantErr: "cannot be combined"},
		{name: "unknown flag", argv: []string{"--nope"}, wantErr: "unknown flag"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o, err := parseRemoveArgs(tt.argv)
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

// TestRemoveOwnedSkill verifies remove deletes the store copy, the agent
// link, and the lock entry — and leaves the upstream-managed skill alone.
func TestRemoveOwnedSkill(t *testing.T) {
	proj := setupProjectWithSkill(t)

	var out, errOut bytes.Buffer
	code := Main([]string{"remove", "-y", "pdf"}, &out, &errOut)
	if code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}

	for _, p := range []string{
		filepath.Join(proj, ".agents", "skills", "pdf"),
		filepath.Join(proj, ".claude", "skills", "pdf"),
	} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s should be gone", p)
		}
	}

	lockData, err := os.ReadFile(filepath.Join(proj, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(lockData), `"pdf"`) {
		t.Errorf("lock still has pdf: %s", lockData)
	}

	// Upstream-managed skill and upstream lock untouched.
	if _, err := os.Stat(filepath.Join(proj, ".agents", "skills", "web-design")); err != nil {
		t.Error("upstream-managed skill must survive remove")
	}
	upData, _ := os.ReadFile(filepath.Join(proj, "skills-lock.json"))
	if !strings.Contains(string(upData), "web-design") {
		t.Error("upstream skills-lock.json must never be written")
	}
}

func TestRemovePartialPrunesRemovedAgentHashes(t *testing.T) {
	proj := setupProjectWithSkill(t)
	codexDir := filepath.Join(proj, ".codex", "skills", "pdf")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexDir, "SKILL.md"), []byte(testSkillMD), 0o644); err != nil {
		t.Fatal(err)
	}
	body := `{"version":2,"skills":{"pdf":{
		"source":"owner/repo","sourceType":"github","computedHash":"abc",
		"agents":["claude-code","codex"],"agentHashes":{"claude-code":"claude-hash","codex":"codex-hash"},"mode":"copy"
	}}}`
	if err := os.WriteFile(filepath.Join(proj, "unpx-lock.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	if code := Main([]string{"remove", "-y", "-a", "claude-code", "pdf"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	adopted, err := lockReadForTest(filepath.Join(proj, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	entry := adopted.Skills["pdf"]
	if len(entry.Agents) != 1 || entry.Agents[0] != "codex" {
		t.Errorf("remaining agents = %v", entry.Agents)
	}
	if len(entry.AgentHashes) != 1 || entry.AgentHashes["codex"] != "codex-hash" {
		t.Errorf("remaining agent hashes = %+v", entry.AgentHashes)
	}
	if _, err := os.Stat(codexDir); err != nil {
		t.Errorf("remaining codex copy: %v", err)
	}
}

// TestRemoveAll verifies --all removes only unpx-lock entries.
func TestRemoveAll(t *testing.T) {
	proj := setupProjectWithSkill(t)

	var out, errOut bytes.Buffer
	code := Main([]string{"remove", "-y", "--all"}, &out, &errOut)
	if code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	if _, err := os.Stat(filepath.Join(proj, ".agents", "skills", "pdf")); !os.IsNotExist(err) {
		t.Error("pdf should be removed")
	}
	if _, err := os.Stat(filepath.Join(proj, ".agents", "skills", "web-design")); err != nil {
		t.Error("web-design (upstream) must survive --all")
	}
}

// TestRemoveUnknownName verifies an unmatched name errors clearly.
func TestRemoveUnknownName(t *testing.T) {
	setupProjectWithSkill(t)
	var out, errOut bytes.Buffer
	code := Main([]string{"remove", "-y", "nope"}, &out, &errOut)
	if code != ExitError {
		t.Errorf("exit = %d, want 1", code)
	}
	if !strings.Contains(errOut.String(), "no installed skill matches") {
		t.Errorf("stderr = %q", errOut.String())
	}
}

// TestListOutput verifies list groups unpx and upstream tracking relationships.
func TestListOutput(t *testing.T) {
	setupProjectWithSkill(t)
	var out, errOut bytes.Buffer
	code := Main([]string{"list"}, &out, &errOut)
	if code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	got := out.String()
	if !strings.Contains(got, "pdf") {
		t.Errorf("list missing unpx skill: %q", got)
	}
	if !strings.Contains(got, "  npx\n    web-design") {
		t.Errorf("list missing upstream group: %q", got)
	}
}

// TestListMissing verifies lock entries whose path is gone from disk are
// grouped under a Missing section (upstream list.ts parity) and carry
// status "missing" in JSON.
func TestListMissing(t *testing.T) {
	proj := setupProjectWithSkill(t)
	// pdf stays on disk; web-design (upstream lock) is deleted.
	if err := os.RemoveAll(filepath.Join(proj, ".agents", "skills", "web-design")); err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	if code := Main([]string{"list"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	got := out.String()
	if !strings.Contains(got, "Missing: in the lock file, not on disk") {
		t.Errorf("missing section absent: %q", got)
	}
	if !strings.Contains(got, "web-design") {
		t.Errorf("missing entry absent: %q", got)
	}
	// pdf must render as installed, above the Missing section.
	if strings.Index(got, "pdf") > strings.Index(got, "Missing") {
		t.Errorf("pdf listed after Missing section: %q", got)
	}

	out.Reset()
	if code := Main([]string{"list", "--json"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	var entries []listEntry
	if err := json.Unmarshal(out.Bytes(), &entries); err != nil {
		t.Fatalf("json parse: %v\n%s", err, out.String())
	}
	var web *listEntry
	for i := range entries {
		if entries[i].Name == "web-design" {
			web = &entries[i]
		}
	}
	if web == nil || web.Status != "missing" {
		t.Errorf("web-design entry = %+v, want status missing", web)
	}
}

// TestListJSON verifies --json output shape at parity with upstream.
func TestListJSON(t *testing.T) {
	setupProjectWithSkill(t)
	var out, errOut bytes.Buffer
	code := Main([]string{"list", "--json"}, &out, &errOut)
	if code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	var entries []listEntry
	if err := json.Unmarshal(out.Bytes(), &entries); err != nil {
		t.Fatalf("json parse: %v\n%s", err, out.String())
	}
	var pdf, web *listEntry
	for i := range entries {
		switch entries[i].Name {
		case "pdf":
			pdf = &entries[i]
		case "web-design":
			web = &entries[i]
		}
	}
	if pdf == nil || web == nil {
		t.Fatalf("entries = %+v", entries)
	}
	if pdf.ManagedBy != "unpx" || pdf.SourceType != "github" || pdf.Scope != "project" {
		t.Errorf("pdf entry = %+v", pdf)
	}
	if web.ManagedBy != "npx skills" {
		t.Errorf("web entry = %+v", web)
	}
}

// TestListAgentFilter verifies -a excludes skills without a discovered installation for that agent.
func TestListAgentFilter(t *testing.T) {
	setupProjectWithSkill(t)
	var out, errOut bytes.Buffer
	code := Main([]string{"list", "--json", "-a", "adal"}, &out, &errOut)
	if code != ExitOK {
		t.Fatalf("exit = %d", code)
	}
	var entries []listEntry
	if err := json.Unmarshal(out.Bytes(), &entries); err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name == "pdf" {
			t.Error("pdf without an adal installation must be filtered out")
		}
	}
}

// TestInitNamed verifies init scaffolds <name>/SKILL.md with the upstream
// template.
func TestInitNamed(t *testing.T) {
	tmp := t.TempDir()
	origWd, _ := os.Getwd()
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWd) })

	var out, errOut bytes.Buffer
	code := Main([]string{"init", "my-skill"}, &out, &errOut)
	if code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}

	data, err := os.ReadFile(filepath.Join(tmp, "my-skill", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	if !strings.HasPrefix(content, "---\nname: my-skill\ndescription: A brief description of what this skill does\n---") {
		t.Errorf("template mismatch:\n%s", content)
	}
	if !strings.Contains(content, "# my-skill") {
		t.Errorf("missing heading: %s", content)
	}
}

// TestInitUnnamed verifies init without a name uses the current directory.
func TestInitUnnamed(t *testing.T) {
	tmp := t.TempDir()
	origWd, _ := os.Getwd()
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWd) })

	var out, errOut bytes.Buffer
	code := Main([]string{"init"}, &out, &errOut)
	if code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	if _, err := os.Stat(filepath.Join(tmp, "SKILL.md")); err != nil {
		t.Errorf("SKILL.md in cwd: %v", err)
	}
}

// TestInitExisting verifies init refuses to overwrite an existing SKILL.md.
func TestInitExisting(t *testing.T) {
	tmp := t.TempDir()
	origWd, _ := os.Getwd()
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWd) })

	if err := os.WriteFile(filepath.Join(tmp, "SKILL.md"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	code := Main([]string{"init"}, &out, &errOut)
	if code != ExitOK {
		t.Fatalf("exit = %d", code)
	}
	data, _ := os.ReadFile(filepath.Join(tmp, "SKILL.md"))
	if string(data) != "mine" {
		t.Error("existing SKILL.md must not be overwritten")
	}
	if !strings.Contains(out.String(), "already exists") {
		t.Errorf("output = %q", out.String())
	}
}

// TestSanitizeName covers the upstream sanitizeName port.
func TestSanitizeName(t *testing.T) {
	tests := []struct{ in, want string }{
		{"pdf", "pdf"},
		{"ce:review", "ce-review"},
		{"My Skill", "my-skill"},
		{"../evil", "evil"},
		{"--lead--trail--", "lead-trail"},
		{"", "unnamed-skill"},
	}
	for _, tt := range tests {
		if got := sanitizeName(tt.in); got != tt.want {
			t.Errorf("sanitizeName(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
