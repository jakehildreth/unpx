// m4_test.go covers update and check: flag parsing at upstream parity,
// update detection via re-fetch + hash comparison, copy-stays-copy,
// check's link repair, and stray removal (SPEC.md M4 + Failure Atomicity).
// Tests never touch the real network or real agent directories.
package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestParseUpdateArgs covers update/check flag parsing (upstream
// parseUpdateOptions: -g, -p, -y, positionals as skill filter).
func TestParseUpdateArgs(t *testing.T) {
	tests := []struct {
		name    string
		argv    []string
		check   func(t *testing.T, o *updateOptions)
		wantErr string
	}{
		{name: "no flags", argv: nil, check: func(t *testing.T, o *updateOptions) {
			if o.global || o.project || o.yes || len(o.skills) != 0 {
				t.Errorf("unexpected opts: %+v", o)
			}
		}},
		{name: "global short", argv: []string{"-g"}, check: func(t *testing.T, o *updateOptions) {
			if !o.global {
				t.Error("global not set")
			}
		}},
		{name: "project short", argv: []string{"-p"}, check: func(t *testing.T, o *updateOptions) {
			if !o.project {
				t.Error("project not set")
			}
		}},
		{name: "project long", argv: []string{"--project"}, check: func(t *testing.T, o *updateOptions) {
			if !o.project {
				t.Error("project not set")
			}
		}},
		{name: "yes", argv: []string{"-y"}, check: func(t *testing.T, o *updateOptions) {
			if !o.yes {
				t.Error("yes not set")
			}
		}},
		{name: "skill filter", argv: []string{"pdf", "web"}, check: func(t *testing.T, o *updateOptions) {
			if len(o.skills) != 2 || o.skills[0] != "pdf" || o.skills[1] != "web" {
				t.Errorf("skills = %v", o.skills)
			}
		}},
		{name: "bad flag", argv: []string{"--nope"}, wantErr: "unknown flag"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o, err := parseUpdateArgs(tt.argv)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			tt.check(t, o)
		})
	}
}

// setupUpdateProject builds a temp project with skill "pdf" installed by
// unpx from "owner/repo", with the given mode and agents, and returns the
// project dir plus the current on-disk hash.
func setupUpdateProject(t *testing.T, mode string, agents []string) (proj string) {
	t.Helper()
	proj = t.TempDir()

	store := filepath.Join(proj, ".agents", "skills", "pdf")
	if err := os.MkdirAll(store, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store, "SKILL.md"), []byte(testSkillMD), 0o644); err != nil {
		t.Fatal(err)
	}

	hash, err := computeHash(store)
	if err != nil {
		t.Fatal(err)
	}

	agentList, _ := json.Marshal(agents)
	lk := `{"version":1,"skills":{"pdf":{"source":"owner/repo","sourceUrl":"https://github.com/owner/repo","sourceType":"github","ref":"main","skillPath":"","computedHash":"` + hash + `","agents":` + string(agentList) + `,"mode":"` + mode + `"}}}`
	if err := os.WriteFile(filepath.Join(proj, "unpx-lock.json"), []byte(lk), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, a := range agents {
		var dir string
		switch a {
		case "claude-code":
			dir = filepath.Join(proj, ".claude", "skills", "pdf")
		case "codex":
			dir = filepath.Join(proj, ".codex", "skills", "pdf")
		default:
			t.Fatalf("test helper lacks agent %q", a)
		}
		if mode == "copy" {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(testSkillMD), 0o644); err != nil {
				t.Fatal(err)
			}
		} else {
			if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
				t.Fatal(err)
			}
			rel, err := filepath.Rel(filepath.Dir(dir), store)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(rel, dir); err != nil {
				t.Fatal(err)
			}
		}
	}

	origWd, _ := os.Getwd()
	if err := os.Chdir(proj); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWd) })
	return proj
}

// fakeRepoServer serves a tarball of the given SKILL.md content at any path.
func fakeRepoServer(t *testing.T, skillMD string) *httptest.Server {
	t.Helper()
	payload := tarGzForAdd(t, "repo-main", map[string]string{"SKILL.md": skillMD})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(payload)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestUpdateUpToDate verifies update leaves an unchanged skill alone and
// reports it as current.
func TestUpdateUpToDate(t *testing.T) {
	setupUpdateProject(t, "symlink", []string{"claude-code"})
	srv := fakeRepoServer(t, testSkillMD)
	restore := stubFetchClient(srv)
	defer restore()

	var out, errOut bytes.Buffer
	code := Main([]string{"update", "-y", "-p"}, &out, &errOut)
	if code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	if strings.Contains(out.String(), "Updating") {
		t.Errorf("unchanged skill must not be reinstalled: %q", out.String())
	}
}

// TestUpdateChangedSkill verifies update reinstalls when the source content
// changed, and refreshes the lock hash.
func TestUpdateChangedSkill(t *testing.T) {
	proj := setupUpdateProject(t, "symlink", []string{"claude-code"})

	changed := "---\nname: pdf\ndescription: v2\n---\n\n# pdf skill v2\n"
	srv := fakeRepoServer(t, changed)
	restore := stubFetchClient(srv)
	defer restore()

	var out, errOut bytes.Buffer
	code := Main([]string{"update", "-y", "-p"}, &out, &errOut)
	if code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}

	data, err := os.ReadFile(filepath.Join(proj, ".agents", "skills", "pdf", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != changed {
		t.Errorf("store SKILL.md not updated: %q", data)
	}

	lk, err := lockReadForTest(filepath.Join(proj, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	newHash, err := computeHash(filepath.Join(proj, ".agents", "skills", "pdf"))
	if err != nil {
		t.Fatal(err)
	}
	if lk.Skills["pdf"].ComputedHash != newHash {
		t.Errorf("lock hash not refreshed: %q want %q", lk.Skills["pdf"].ComputedHash, newHash)
	}
}

// TestUpdateCopyStaysCopy verifies a skill recorded as mode=copy is
// reinstalled as a real copy, not a link.
func TestUpdateCopyStaysCopy(t *testing.T) {
	proj := setupUpdateProject(t, "copy", []string{"claude-code"})

	changed := "---\nname: pdf\ndescription: v2\n---\n\n# v2\n"
	srv := fakeRepoServer(t, changed)
	restore := stubFetchClient(srv)
	defer restore()

	var out, errOut bytes.Buffer
	code := Main([]string{"update", "-y", "-p"}, &out, &errOut)
	if code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}

	agentSkill := filepath.Join(proj, ".claude", "skills", "pdf")
	fi, err := os.Lstat(agentSkill)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		t.Error("copy-mode skill became a symlink after update")
	}
	data, err := os.ReadFile(filepath.Join(agentSkill, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != changed {
		t.Errorf("agent copy not updated: %q", data)
	}
}

func TestUpdateCopyRecordsFilteredAgentHash(t *testing.T) {
	proj := setupUpdateProject(t, "copy", []string{"claude-code"})
	changed := "---\nname: pdf\ndescription: v2\n---\n\n# v2\n"
	payload := tarGzForAdd(t, "repo-main", map[string]string{
		"SKILL.md":                  changed,
		"node_modules/pkg/index.js": "excluded from agent copies",
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer srv.Close()
	defer stubFetchClient(srv)()

	var out, errOut bytes.Buffer
	if code := Main([]string{"update", "-y", "-p"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	adopted, err := lockReadForTest(filepath.Join(proj, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	canonicalHash, err := computeHash(filepath.Join(proj, ".agents", "skills", "pdf"))
	if err != nil {
		t.Fatal(err)
	}
	agentHash, err := computeHash(filepath.Join(proj, ".claude", "skills", "pdf"))
	if err != nil {
		t.Fatal(err)
	}
	entry := adopted.Skills["pdf"]
	if entry.ComputedHash != canonicalHash || entry.RemoteHash != canonicalHash {
		t.Errorf("updated canonical baselines = %+v, canonical %q", entry, canonicalHash)
	}
	if entry.AgentHashes["claude-code"] != agentHash || agentHash == canonicalHash {
		t.Errorf("updated agent baseline = %q, actual %q, canonical %q", entry.AgentHashes["claude-code"], agentHash, canonicalHash)
	}
}

// TestUpdateSkillFilter verifies positional skill names limit the update.
func TestUpdateSkillFilter(t *testing.T) {
	setupUpdateProject(t, "symlink", []string{"claude-code"})

	changed := "---\nname: pdf\ndescription: v2\n---\n\n# v2\n"
	srv := fakeRepoServer(t, changed)
	restore := stubFetchClient(srv)
	defer restore()

	var out, errOut bytes.Buffer
	code := Main([]string{"update", "-y", "-p", "other-skill"}, &out, &errOut)
	if code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	if strings.Contains(out.String(), "Updating pdf") {
		t.Errorf("filtered-out skill was updated: %q", out.String())
	}
}

// TestCheckRepairsBrokenLink deletes the store copy (breaking the agent
// symlink) and verifies check re-links it from a repaired store entry.
// Junction repair on Windows shares this path (link.Install).
func TestCheckRepairsBrokenLink(t *testing.T) {
	proj := setupUpdateProject(t, "symlink", []string{"claude-code"})

	// Break the link: replace the agent symlink with a dangling one.
	agentSkill := filepath.Join(proj, ".claude", "skills", "pdf")
	if err := os.Remove(agentSkill); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(proj, ".agents", "skills", "gone"), agentSkill); err != nil {
		t.Fatal(err)
	}

	srv := fakeRepoServer(t, testSkillMD)
	restore := stubFetchClient(srv)
	defer restore()

	var out, errOut bytes.Buffer
	code := Main([]string{"check", "-y", "-p"}, &out, &errOut)
	if code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}

	if _, err := os.Stat(filepath.Join(agentSkill, "SKILL.md")); err != nil {
		t.Errorf("agent link not repaired: %v", err)
	}
}

// TestCheckRemovesStrays verifies check removes a store folder and an agent
// link that unpx made but never locked (SPEC.md Failure Atomicity).
func TestCheckRemovesStrays(t *testing.T) {
	proj := setupUpdateProject(t, "symlink", []string{"claude-code"})

	// Stray store folder: present on disk, absent from the lock.
	stray := filepath.Join(proj, ".agents", "skills", "stray-skill")
	if err := os.MkdirAll(stray, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stray, "SKILL.md"), []byte(testSkillMD), 0o644); err != nil {
		t.Fatal(err)
	}

	srv := fakeRepoServer(t, testSkillMD)
	restore := stubFetchClient(srv)
	defer restore()

	var out, errOut bytes.Buffer
	code := Main([]string{"check", "-y", "-p"}, &out, &errOut)
	if code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	if _, err := os.Stat(stray); !os.IsNotExist(err) {
		t.Errorf("stray store folder still present (err = %v)", err)
	}
}

// TestCheckKeepsForeignDirs verifies check never removes store folders that
// don't look unpx-made (user-authored skills).
func TestCheckKeepsForeignDirs(t *testing.T) {
	proj := setupUpdateProject(t, "symlink", []string{"claude-code"})

	// A folder without a SKILL.md does not look like an unpx install stray.
	foreign := filepath.Join(proj, ".agents", "skills", "my-notes")
	if err := os.MkdirAll(foreign, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(foreign, "notes.txt"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}

	srv := fakeRepoServer(t, testSkillMD)
	restore := stubFetchClient(srv)
	defer restore()

	var out, errOut bytes.Buffer
	code := Main([]string{"check", "-y", "-p"}, &out, &errOut)
	if code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	if _, err := os.Stat(foreign); err != nil {
		t.Errorf("foreign dir removed: %v", err)
	}
}

// TestCheckReportsOutdated verifies check mode reports updates without
// installing them and exits 1 (upstream runUpdate check mode).
func TestCheckReportsOutdated(t *testing.T) {
	setupUpdateProject(t, "symlink", []string{"claude-code"})

	changed := "---\nname: pdf\ndescription: v2\n---\n\n# v2\n"
	srv := fakeRepoServer(t, changed)
	restore := stubFetchClient(srv)
	defer restore()

	var out, errOut bytes.Buffer
	code := Main([]string{"check", "-y", "-p"}, &out, &errOut)
	if code != ExitError {
		t.Fatalf("exit = %d, want 1 (outdated skills)", code)
	}
	if !strings.Contains(out.String(), "has an update") {
		t.Errorf("outdated report missing: %q", out.String())
	}

	// Store must be untouched.
	data, err := os.ReadFile(filepath.Join(".agents", "skills", "pdf", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != testSkillMD {
		t.Errorf("check modified the store: %q", data)
	}
}

// TestCheckKeepsUpstreamManagedSkills is the regression test for the stray
// bug: the store is shared with npx skills (Decision 8), so check must never
// remove a folder the upstream lock owns, even though unpx's lock does not
// list it. This bug deleted real user installs during development.
func TestCheckKeepsUpstreamManagedSkills(t *testing.T) {
	proj := setupUpdateProject(t, "symlink", []string{"claude-code"})

	// Upstream-managed skill: on disk in the shared store, listed in the
	// upstream project lock, absent from the unpx lock.
	upStore := filepath.Join(proj, ".agents", "skills", "web-design")
	if err := os.MkdirAll(upStore, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(upStore, "SKILL.md"), []byte("# web\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	up := `{"version":2,"skills":{"web-design":{"source":"vercel-labs/skills","sourceType":"github","computedHash":"def"}}}`
	if err := os.WriteFile(filepath.Join(proj, "skills-lock.json"), []byte(up), 0o644); err != nil {
		t.Fatal(err)
	}

	srv := fakeRepoServer(t, testSkillMD)
	restore := stubFetchClient(srv)
	defer restore()

	var out, errOut bytes.Buffer
	code := Main([]string{"check", "-y", "-p"}, &out, &errOut)
	if code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	if _, err := os.Stat(upStore); err != nil {
		t.Errorf("check removed upstream-managed skill: %v", err)
	}
	if strings.Contains(out.String(), "removing stray web-design") {
		t.Errorf("upstream-managed skill reported as stray: %q", out.String())
	}
}
