// m4_test.go covers update and check: flag parsing at upstream parity,
// update detection via re-fetch + hash comparison, copy-stays-copy,
// check's link repair, and stray removal (SPEC.md M4 + Failure Atomicity).
// Tests never touch the real network or real agent directories.
package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unpx/internal/link"
	"unpx/internal/lock"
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
		{name: "content assignments", argv: []string{"--content", "pdf=preserve", "--content=web=replace"}, check: func(t *testing.T, o *updateOptions) {
			if o.content["pdf"] != "preserve" || o.content["web"] != "replace" {
				t.Errorf("content = %v", o.content)
			}
		}},
		{name: "bad flag", argv: []string{"--nope"}, wantErr: "unknown flag"},
		{name: "missing content value", argv: []string{"--content"}, wantErr: "requires a value"},
		{name: "invalid content assignment", argv: []string{"--content", "pdf=overwrite"}, wantErr: "invalid --content assignment"},
		{name: "duplicate content assignment", argv: []string{"--content", "pdf=preserve", "--content", "pdf=replace"}, wantErr: "duplicate --content assignment"},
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

func setupUpdateGlobalSkill(t *testing.T, canonical string) string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(home, ".agents", "skills", "pdf")
	if err := os.MkdirAll(store, 0o755); err != nil {
		t.Fatal(err)
	}
	canonicalPath := filepath.Join(store, "SKILL.md")
	if err := os.WriteFile(canonicalPath, []byte(canonical), 0o644); err != nil {
		t.Fatal(err)
	}
	baseline := hashUpdateContent(t, testSkillMD)
	path, err := lock.GlobalLockPath()
	if err != nil {
		t.Fatal(err)
	}
	lk := &lock.File{Version: lock.CurrentVersion, Skills: map[string]lock.Entry{
		"pdf": {
			Source: "owner/repo", SourceURL: "https://github.com/owner/repo", SourceType: "github",
			ComputedHash: baseline, RemoteHash: baseline,
		},
	}}
	if err := lock.Write(path, lk); err != nil {
		t.Fatal(err)
	}
	return canonicalPath
}

func setupUpdateGlobalCopy(t *testing.T, canonical string) (string, string) {
	t.Helper()
	canonicalPath := setupUpdateGlobalSkill(t, canonical)
	agentDir, err := agentSkillsDir("claude-code", true)
	if err != nil {
		t.Fatal(err)
	}
	agentPath := filepath.Join(agentDir, "pdf", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(agentPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agentPath, []byte(canonical), 0o644); err != nil {
		t.Fatal(err)
	}
	path, err := lock.GlobalLockPath()
	if err != nil {
		t.Fatal(err)
	}
	lk, err := lockReadForTest(path)
	if err != nil {
		t.Fatal(err)
	}
	entry := lk.Skills["pdf"]
	entry.Agents = []string{"claude-code"}
	entry.Mode = lock.ModeCopy
	entry.AgentHashes = map[string]string{"claude-code": hashUpdateContent(t, canonical)}
	lk.Skills["pdf"] = entry
	if err := lock.Write(path, lk); err != nil {
		t.Fatal(err)
	}
	return canonicalPath, agentPath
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

func hashUpdateContent(t *testing.T, skillMD string) string {
	t.Helper()
	return hashUpdateFiles(t, map[string]string{"SKILL.md": skillMD})
}

func hashUpdateFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	hash, err := computeHash(dir)
	if err != nil {
		t.Fatal(err)
	}
	return hash
}

func setUpdateBaselines(t *testing.T, proj, computedHash, remoteHash string) {
	t.Helper()
	path := filepath.Join(proj, "unpx-lock.json")
	lk, err := lockReadForTest(path)
	if err != nil {
		t.Fatal(err)
	}
	entry := lk.Skills["pdf"]
	entry.ComputedHash = computedHash
	entry.RemoteHash = remoteHash
	lk.Skills["pdf"] = entry
	if err := lock.Write(path, lk); err != nil {
		t.Fatal(err)
	}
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

func TestUpdateYesDoesNotResolveContent(t *testing.T) {
	drifted := "---\nname: pdf\ndescription: local\n---\n\n# local edits\n"
	changed := "---\nname: pdf\ndescription: remote\n---\n\n# remote update\n"
	tests := []struct {
		name              string
		canonical         string
		remote            string
		preservedBaseline bool
		unresolved        bool
	}{
		{name: "local drift", canonical: drifted, remote: testSkillMD},
		{name: "preserved local remote update", canonical: drifted, remote: changed, preservedBaseline: true},
		{name: "unresolved baseline", canonical: drifted, remote: changed, unresolved: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			proj := setupUpdateProject(t, "symlink", []string{"claude-code"})
			canonicalPath := filepath.Join(proj, ".agents", "skills", "pdf", "SKILL.md")
			if err := os.WriteFile(canonicalPath, []byte(tt.canonical), 0o644); err != nil {
				t.Fatal(err)
			}
			if tt.unresolved {
				setUpdateBaselines(t, proj, "", "")
			} else if tt.preservedBaseline {
				setUpdateBaselines(t, proj, hashUpdateContent(t, tt.canonical), hashUpdateContent(t, testSkillMD))
			}
			srv := fakeRepoServer(t, tt.remote)
			defer stubFetchClient(srv)()

			var out, errOut bytes.Buffer
			code := Main([]string{"update", "-y", "-p"}, &out, &errOut)
			if code == ExitOK {
				t.Fatalf("update silently resolved content: stdout = %q, stderr = %q", out.String(), errOut.String())
			}
			data, err := os.ReadFile(canonicalPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != tt.canonical {
				t.Errorf("canonical content changed without a decision: %q", data)
			}
		})
	}
}

func TestUpdateInteractiveContentResolution(t *testing.T) {
	drifted := "---\nname: pdf\ndescription: local\n---\n\n# local edits\n"
	proj := setupUpdateProject(t, "symlink", []string{"claude-code"})
	canonicalPath := filepath.Join(proj, ".agents", "skills", "pdf", "SKILL.md")
	if err := os.WriteFile(canonicalPath, []byte(drifted), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := fakeRepoServer(t, testSkillMD)
	defer stubFetchClient(srv)()
	useFakeAdoptInteraction(t, &fakeAdoptPicker{scope: "preserve"})

	var out, errOut bytes.Buffer
	if code := Main([]string{"update", "-y", "-p"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
	}
	data, err := os.ReadFile(canonicalPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != drifted {
		t.Errorf("interactive preserve changed canonical content: %q", data)
	}
}

func TestUpdateInteractiveRechecksConcurrentCanonicalEdits(t *testing.T) {
	drifted := "---\nname: pdf\ndescription: local\n---\n\n# local edits\n"
	changed := "---\nname: pdf\ndescription: remote\n---\n\n# remote update\n"
	concurrent := "---\nname: zzz\ndescription: concurrent\n---\n\n# new edit during prompt\n"
	addSecondSkill := func(t *testing.T, proj, canonical, computedHash, remoteHash string) string {
		t.Helper()
		canonicalPath := filepath.Join(proj, ".agents", "skills", "zzz", "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(canonicalPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(canonicalPath, []byte(canonical), 0o644); err != nil {
			t.Fatal(err)
		}
		lockPath := filepath.Join(proj, "unpx-lock.json")
		lk, err := lockReadForTest(lockPath)
		if err != nil {
			t.Fatal(err)
		}
		lk.Skills["zzz"] = lock.Entry{
			Source: "owner/repo", SourceURL: "https://github.com/owner/repo", SourceType: "github",
			ComputedHash: computedHash, RemoteHash: remoteHash, Mode: lock.ModeSymlink,
		}
		if err := lock.Write(lockPath, lk); err != nil {
			t.Fatal(err)
		}
		return canonicalPath
	}

	t.Run("routine replacement does not overwrite a new edit", func(t *testing.T) {
		proj := setupUpdateProject(t, "symlink", []string{"claude-code"})
		if err := os.WriteFile(filepath.Join(proj, ".agents", "skills", "pdf", "SKILL.md"), []byte(drifted), 0o644); err != nil {
			t.Fatal(err)
		}
		secondPath := addSecondSkill(t, proj, testSkillMD, hashUpdateContent(t, testSkillMD), hashUpdateContent(t, testSkillMD))
		srv := fakeRepoServer(t, changed)
		defer stubFetchClient(srv)()
		picker := &fakeAdoptPicker{scope: "preserve", onSelect: func() {
			if err := os.WriteFile(secondPath, []byte(concurrent), 0o644); err != nil {
				t.Errorf("edit second skill during first prompt: %v", err)
			}
		}}
		useFakeAdoptInteraction(t, picker)

		var out, errOut bytes.Buffer
		if code := Main([]string{"update", "-y", "-p"}, &out, &errOut); code != ExitError {
			t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
		}
		data, err := os.ReadFile(secondPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != concurrent {
			t.Errorf("routine update overwrote concurrent edit: %q", data)
		}
		lk, err := lockReadForTest(filepath.Join(proj, "unpx-lock.json"))
		if err != nil {
			t.Fatal(err)
		}
		entry := lk.Skills["zzz"]
		if entry.ComputedHash != hashUpdateContent(t, testSkillMD) || entry.RemoteHash != hashUpdateContent(t, testSkillMD) {
			t.Errorf("concurrent edit was acknowledged with stale baselines: %+v", entry)
		}
	})

	t.Run("preserve acknowledges the fresh edit rather than the cached hash", func(t *testing.T) {
		proj := setupUpdateProject(t, "symlink", []string{"claude-code"})
		if err := os.WriteFile(filepath.Join(proj, ".agents", "skills", "pdf", "SKILL.md"), []byte(drifted), 0o644); err != nil {
			t.Fatal(err)
		}
		secondPath := addSecondSkill(t, proj, drifted, hashUpdateContent(t, drifted), hashUpdateContent(t, testSkillMD))
		srv := fakeRepoServer(t, changed)
		defer stubFetchClient(srv)()
		picker := &fakeAdoptPicker{scope: "preserve", onSelect: func() {
			if err := os.WriteFile(secondPath, []byte(concurrent), 0o644); err != nil {
				t.Errorf("edit second skill during first prompt: %v", err)
			}
		}}
		useFakeAdoptInteraction(t, picker)

		var out, errOut bytes.Buffer
		if code := Main([]string{"update", "-y", "-p"}, &out, &errOut); code != ExitOK {
			t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
		}
		data, err := os.ReadFile(secondPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != concurrent {
			t.Errorf("preserve changed concurrent edit: %q", data)
		}
		lk, err := lockReadForTest(filepath.Join(proj, "unpx-lock.json"))
		if err != nil {
			t.Fatal(err)
		}
		entry := lk.Skills["zzz"]
		if entry.ComputedHash != hashUpdateContent(t, concurrent) || entry.RemoteHash != hashUpdateContent(t, changed) {
			t.Errorf("preserve acknowledged stale hashes: %+v", entry)
		}
	})
}

func TestUpdateBothScopesContentKeys(t *testing.T) {
	drifted := "---\nname: pdf\ndescription: local\n---\n\n# local edits\n"
	t.Run("bare duplicate key is ambiguous", func(t *testing.T) {
		isolateGlobal(t)
		proj := setupUpdateProject(t, "symlink", []string{"claude-code"})
		projectPath := filepath.Join(proj, ".agents", "skills", "pdf", "SKILL.md")
		if err := os.WriteFile(projectPath, []byte(drifted), 0o644); err != nil {
			t.Fatal(err)
		}
		globalPath := setupUpdateGlobalSkill(t, drifted)
		srv := fakeRepoServer(t, testSkillMD)
		defer stubFetchClient(srv)()

		var out, errOut bytes.Buffer
		code := Main([]string{"update", "-y", "-g", "-p", "pdf", "--content", "pdf=preserve"}, &out, &errOut)
		if code != ExitUsage || !strings.Contains(errOut.String(), "ambiguous") {
			t.Fatalf("exit = %d, stderr = %q, want ambiguous usage error", code, errOut.String())
		}
		for _, path := range []string{projectPath, globalPath} {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != drifted {
				t.Errorf("%s changed with an ambiguous key: %q", path, data)
			}
		}
	})

	t.Run("qualified keys select both scopes", func(t *testing.T) {
		isolateGlobal(t)
		proj := setupUpdateProject(t, "symlink", []string{"claude-code"})
		projectPath := filepath.Join(proj, ".agents", "skills", "pdf", "SKILL.md")
		if err := os.WriteFile(projectPath, []byte(drifted), 0o644); err != nil {
			t.Fatal(err)
		}
		globalPath := setupUpdateGlobalSkill(t, drifted)
		srv := fakeRepoServer(t, testSkillMD)
		defer stubFetchClient(srv)()

		var out, errOut bytes.Buffer
		code := Main([]string{"update", "-y", "-g", "-p", "pdf", "--content", "project:pdf=preserve", "--content", "global:pdf=replace"}, &out, &errOut)
		if code != ExitOK {
			t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
		}
		projectData, err := os.ReadFile(projectPath)
		if err != nil {
			t.Fatal(err)
		}
		globalData, err := os.ReadFile(globalPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(projectData) != drifted || string(globalData) != testSkillMD {
			t.Errorf("scope resolutions: project = %q, global = %q", projectData, globalData)
		}
	})

	t.Run("inapplicable key blocks earlier scope mutation", func(t *testing.T) {
		isolateGlobal(t)
		setupUpdateProject(t, "symlink", []string{"claude-code"})
		globalPath := setupUpdateGlobalSkill(t, drifted)
		srv := fakeRepoServer(t, testSkillMD)
		defer stubFetchClient(srv)()

		var out, errOut bytes.Buffer
		code := Main([]string{"update", "-y", "-g", "-p", "pdf", "--content", "global:pdf=replace", "--content", "project:pdf=preserve"}, &out, &errOut)
		if code != ExitUsage || !strings.Contains(errOut.String(), "not applicable") {
			t.Fatalf("exit = %d, stderr = %q, want inapplicable usage error", code, errOut.String())
		}
		data, err := os.ReadFile(globalPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != drifted {
			t.Errorf("global content changed before validation completed: %q", data)
		}
	})
}

func TestUpdateResolvesCanonicalContent(t *testing.T) {
	drifted := "---\nname: pdf\ndescription: local\n---\n\n# local edits\n"
	changed := "---\nname: pdf\ndescription: remote\n---\n\n# remote update\n"
	tests := []struct {
		name              string
		canonical         string
		remote            string
		preservedBaseline bool
		unresolved        bool
		resolution        string
		wantCanonical     string
	}{
		{name: "preserve local drift", canonical: drifted, remote: testSkillMD, resolution: "preserve", wantCanonical: drifted},
		{name: "replace local drift", canonical: drifted, remote: testSkillMD, resolution: "replace", wantCanonical: testSkillMD},
		{name: "preserve preserved local remote update", canonical: drifted, remote: changed, preservedBaseline: true, resolution: "preserve", wantCanonical: drifted},
		{name: "replace preserved local remote update", canonical: drifted, remote: changed, preservedBaseline: true, resolution: "replace", wantCanonical: changed},
		{name: "preserve conflict", canonical: drifted, remote: changed, resolution: "preserve", wantCanonical: drifted},
		{name: "replace conflict", canonical: drifted, remote: changed, resolution: "replace", wantCanonical: changed},
		{name: "preserve unresolved baseline", canonical: drifted, remote: changed, unresolved: true, resolution: "preserve", wantCanonical: drifted},
		{name: "replace unresolved baseline", canonical: drifted, remote: changed, unresolved: true, resolution: "replace", wantCanonical: changed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			proj := setupUpdateProject(t, "symlink", []string{"claude-code"})
			canonicalPath := filepath.Join(proj, ".agents", "skills", "pdf", "SKILL.md")
			if err := os.WriteFile(canonicalPath, []byte(tt.canonical), 0o644); err != nil {
				t.Fatal(err)
			}
			if tt.unresolved {
				setUpdateBaselines(t, proj, "", "")
			} else if tt.preservedBaseline {
				setUpdateBaselines(t, proj, hashUpdateContent(t, tt.canonical), hashUpdateContent(t, testSkillMD))
			}
			srv := fakeRepoServer(t, tt.remote)
			defer stubFetchClient(srv)()

			var out, errOut bytes.Buffer
			code := Main([]string{"update", "-y", "-p", "--content", "pdf=" + tt.resolution}, &out, &errOut)
			if code != ExitOK {
				t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
			}
			data, err := os.ReadFile(canonicalPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != tt.wantCanonical {
				t.Errorf("canonical content = %q, want %q", data, tt.wantCanonical)
			}
			lk, err := lockReadForTest(filepath.Join(proj, "unpx-lock.json"))
			if err != nil {
				t.Fatal(err)
			}
			entry := lk.Skills["pdf"]
			wantLocal := hashUpdateContent(t, tt.wantCanonical)
			wantRemote := hashUpdateContent(t, tt.remote)
			if entry.ComputedHash != wantLocal || entry.RemoteHash != wantRemote {
				t.Errorf("baselines = local %q remote %q, want local %q remote %q", entry.ComputedHash, entry.RemoteHash, wantLocal, wantRemote)
			}
		})
	}
}

func TestUpdateContentKeyValidation(t *testing.T) {
	drifted := "---\nname: pdf\ndescription: local\n---\n\n# local edits\n"
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{name: "unknown key", args: []string{"--content", "pdf=preserve", "--content", "ghost=preserve"}, wantErr: "unknown skill key"},
		{name: "duplicate qualified alias", args: []string{"--content", "pdf=preserve", "--content", "project:pdf=replace"}, wantErr: "duplicate --content assignment"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			proj := setupUpdateProject(t, "symlink", []string{"claude-code"})
			canonicalPath := filepath.Join(proj, ".agents", "skills", "pdf", "SKILL.md")
			if err := os.WriteFile(canonicalPath, []byte(drifted), 0o644); err != nil {
				t.Fatal(err)
			}
			srv := fakeRepoServer(t, testSkillMD)
			defer stubFetchClient(srv)()
			args := append([]string{"update", "-y", "-p"}, tt.args...)

			var out, errOut bytes.Buffer
			if code := Main(args, &out, &errOut); code != ExitUsage {
				t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
			}
			if !strings.Contains(errOut.String(), tt.wantErr) {
				t.Errorf("stderr = %q, want %q", errOut.String(), tt.wantErr)
			}
			data, err := os.ReadFile(canonicalPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != drifted {
				t.Errorf("content changed during key validation: %q", data)
			}
		})
	}
}

func TestUpdateFilterSkipsUnresolvedUnselectedSkill(t *testing.T) {
	proj := setupUpdateProject(t, "symlink", []string{"claude-code"})
	lockPath := filepath.Join(proj, "unpx-lock.json")
	lk, err := lockReadForTest(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	lk.Skills["broken"] = lock.Entry{
		Source: "owner/broken", SourceURL: "https://github.com/owner/broken", SourceType: "github",
	}
	if err := lock.Write(lockPath, lk); err != nil {
		t.Fatal(err)
	}
	srv := fakeRepoServer(t, testSkillMD)
	defer stubFetchClient(srv)()

	var out, errOut bytes.Buffer
	if code := Main([]string{"update", "-y", "-p", "pdf"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
	}
}

func TestUpdateLocalSourceDrift(t *testing.T) {
	drifted := "---\nname: pdf\ndescription: local\n---\n\n# local edits\n"
	proj := setupUpdateProject(t, "symlink", []string{"claude-code"})
	canonicalPath := filepath.Join(proj, ".agents", "skills", "pdf", "SKILL.md")
	if err := os.WriteFile(canonicalPath, []byte(drifted), 0o644); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(proj, "unpx-lock.json")
	lk, err := lockReadForTest(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	entry := lk.Skills["pdf"]
	entry.Source = proj
	entry.SourceURL = ""
	entry.SourceType = "local"
	entry.RemoteHash = ""
	lk.Skills["pdf"] = entry
	if err := lock.Write(lockPath, lk); err != nil {
		t.Fatal(err)
	}

	var checkOut, checkErr bytes.Buffer
	if code := Main([]string{"check", "-y", "-p"}, &checkOut, &checkErr); code != ExitError {
		t.Fatalf("check exit = %d, stderr = %q", code, checkErr.String())
	}
	if !strings.Contains(checkOut.String(), "local drift") || strings.Contains(checkOut.String(), "remote update") {
		t.Errorf("local source state = %q", checkOut.String())
	}

	var out, errOut bytes.Buffer
	if code := Main([]string{"update", "-y", "-p", "--content", "pdf=preserve"}, &out, &errOut); code != ExitOK {
		t.Fatalf("update exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
	}
	data, err := os.ReadFile(canonicalPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != drifted {
		t.Errorf("preserve changed local source content: %q", data)
	}
	lk, err = lockReadForTest(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	entry = lk.Skills["pdf"]
	if entry.ComputedHash != hashUpdateContent(t, drifted) || entry.RemoteHash != "" {
		t.Errorf("local source baselines = %+v", entry)
	}
}

func TestUpdateNormalizesLegacySkillPath(t *testing.T) {
	changed := "---\nname: pdf\ndescription: remote\n---\n\n# remote update\n"
	for _, skillPath := range []string{"skills/pdf", "skills/pdf/SKILL.md"} {
		t.Run(skillPath, func(t *testing.T) {
			proj := setupUpdateProject(t, "symlink", []string{"claude-code"})
			lockPath := filepath.Join(proj, "unpx-lock.json")
			lk, err := lockReadForTest(lockPath)
			if err != nil {
				t.Fatal(err)
			}
			entry := lk.Skills["pdf"]
			entry.SkillPath = skillPath
			lk.Skills["pdf"] = entry
			if err := lock.Write(lockPath, lk); err != nil {
				t.Fatal(err)
			}
			payload := tarGzForAdd(t, "repo-main", map[string]string{"skills/pdf/SKILL.md": changed})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write(payload)
			}))
			defer srv.Close()
			defer stubFetchClient(srv)()

			var out, errOut bytes.Buffer
			if code := Main([]string{"update", "-y", "-p"}, &out, &errOut); code != ExitOK {
				t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
			}
			data, err := os.ReadFile(filepath.Join(proj, ".agents", "skills", "pdf", "SKILL.md"))
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != changed {
				t.Errorf("canonical content = %q, want remote content", data)
			}
			lk, err = lockReadForTest(lockPath)
			if err != nil {
				t.Fatal(err)
			}
			if lk.Skills["pdf"].SkillPath != skillPath {
				t.Errorf("skillPath rewritten to %q", lk.Skills["pdf"].SkillPath)
			}
		})
	}
}

func TestReinstallSkillGuardsCanonicalAfterStaging(t *testing.T) {
	changed := "---\nname: pdf\ndescription: remote\n---\n\n# remote update\n"
	concurrent := "---\nname: pdf\ndescription: concurrent\n---\n\n# edit after staging\n"
	tests := []struct {
		name            string
		initiallyAbsent bool
		resolution      string
	}{
		{name: "edit existing canonical"},
		{name: "missing canonical reappears", initiallyAbsent: true, resolution: "replace"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			proj := setupUpdateProject(t, "symlink", []string{"claude-code"})
			storeDir := filepath.Join(proj, ".agents", "skills")
			canonicalDir := filepath.Join(storeDir, "pdf")
			if tt.initiallyAbsent {
				if err := os.RemoveAll(canonicalDir); err != nil {
					t.Fatal(err)
				}
			}
			lk, err := lockReadForTest(filepath.Join(proj, "unpx-lock.json"))
			if err != nil {
				t.Fatal(err)
			}
			entry := lk.Skills["pdf"]
			fetchedRoot := t.TempDir()
			if err := os.WriteFile(filepath.Join(fetchedRoot, "SKILL.md"), []byte(changed), 0o644); err != nil {
				t.Fatal(err)
			}
			inspection := &updateInspection{
				state: updateRemote, currentHash: entry.ComputedHash,
				remoteHash: hashUpdateContent(t, changed), fetchedRoot: fetchedRoot,
				canonicalAbsent: tt.initiallyAbsent,
			}
			if tt.initiallyAbsent {
				inspection.state = updateContentConflict
				inspection.currentHash = ""
			}
			work := updateWork{name: "pdf", entry: entry, inspection: inspection, resolution: tt.resolution}

			err = reinstallSkill(&work, storeDir, func() error {
				if err := os.MkdirAll(canonicalDir, 0o755); err != nil {
					return err
				}
				return os.WriteFile(filepath.Join(canonicalDir, "SKILL.md"), []byte(concurrent), 0o644)
			})
			if err == nil {
				t.Fatal("replacement succeeded after canonical content changed during staging")
			}
			data, err := os.ReadFile(filepath.Join(canonicalDir, "SKILL.md"))
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != concurrent {
				t.Errorf("post-staging edit was overwritten: %q", data)
			}
		})
	}
}

func TestReinstallSkillPreservesDanglingLinksAfterStaging(t *testing.T) {
	changed := "---\nname: pdf\ndescription: remote\n---\n\n# remote update\n"
	for _, nested := range []bool{false, true} {
		name := "dangling canonical symlink"
		if nested {
			name = "dangling symlink inside canonical directory"
		}
		t.Run(name, func(t *testing.T) {
			proj := setupUpdateProject(t, "symlink", []string{"claude-code"})
			storeDir := filepath.Join(proj, ".agents", "skills")
			canonicalDir := filepath.Join(storeDir, "pdf")
			if err := os.RemoveAll(canonicalDir); err != nil {
				t.Fatal(err)
			}
			lk, err := lockReadForTest(filepath.Join(proj, "unpx-lock.json"))
			if err != nil {
				t.Fatal(err)
			}
			fetchedRoot := t.TempDir()
			if err := os.WriteFile(filepath.Join(fetchedRoot, "SKILL.md"), []byte(changed), 0o644); err != nil {
				t.Fatal(err)
			}
			work := updateWork{
				name: "pdf", entry: lk.Skills["pdf"], resolution: "replace",
				inspection: &updateInspection{
					state: updateContentConflict, remoteHash: hashUpdateContent(t, changed),
					fetchedRoot: fetchedRoot, canonicalAbsent: true,
				},
			}
			reappearedPath := canonicalDir
			err = reinstallSkill(&work, storeDir, func() error {
				if nested {
					if err := os.MkdirAll(canonicalDir, 0o755); err != nil {
						return err
					}
					reappearedPath = filepath.Join(canonicalDir, "reference.md")
				}
				return os.Symlink("missing-target", reappearedPath)
			})
			if err == nil {
				t.Fatal("replacement deleted a reappeared dangling symlink")
			}
			info, err := os.Lstat(reappearedPath)
			if err != nil {
				t.Fatalf("reappeared content did not survive: %v", err)
			}
			if info.Mode()&os.ModeSymlink == 0 {
				t.Errorf("reappeared path mode = %v, want symlink", info.Mode())
			}
		})
	}
}

func TestUpdateReplaceRestoresMissingCanonical(t *testing.T) {
	proj := setupUpdateProject(t, "symlink", []string{"claude-code"})
	canonicalDir := filepath.Join(proj, ".agents", "skills", "pdf")
	if err := os.RemoveAll(canonicalDir); err != nil {
		t.Fatal(err)
	}
	changed := "---\nname: pdf\ndescription: remote\n---\n\n# remote update\n"
	srv := fakeRepoServer(t, changed)
	defer stubFetchClient(srv)()

	var out, errOut bytes.Buffer
	if code := Main([]string{"update", "-y", "-p", "--content", "pdf=replace"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
	}
	data, err := os.ReadFile(filepath.Join(canonicalDir, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != changed {
		t.Errorf("restored canonical content = %q", data)
	}
	lk, err := lockReadForTest(filepath.Join(proj, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	entry := lk.Skills["pdf"]
	wantHash := hashUpdateContent(t, changed)
	if entry.ComputedHash != wantHash || entry.RemoteHash != wantHash {
		t.Errorf("restored baselines = local %q remote %q, want %q", entry.ComputedHash, entry.RemoteHash, wantHash)
	}
}

func TestUpdatePreservesStagingMarkerPayload(t *testing.T) {
	changed := "---\nname: pdf\ndescription: remote\n---\n\n# remote update\n"
	tests := []struct {
		name         string
		collision    string
		collisionDir bool
	}{
		{name: "file", collision: ".unpx-staging"},
		{name: "directory", collision: ".unpx-staging/nested.txt", collisionDir: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			proj := setupUpdateProject(t, "symlink", []string{"claude-code"})
			files := map[string]string{"SKILL.md": changed, tt.collision: "remote payload"}
			payload := tarGzForAdd(t, "repo-main", files)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write(payload)
			}))
			defer srv.Close()
			defer stubFetchClient(srv)()

			var out, errOut bytes.Buffer
			if code := Main([]string{"update", "-y", "-p"}, &out, &errOut); code != ExitOK {
				t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
			}
			canonicalDir := filepath.Join(proj, ".agents", "skills", "pdf")
			data, err := os.ReadFile(filepath.Join(canonicalDir, filepath.FromSlash(tt.collision)))
			if err != nil {
				t.Fatalf("read installed collision payload: %v", err)
			}
			if string(data) != "remote payload" {
				t.Errorf("collision payload = %q", data)
			}
			if tt.collisionDir {
				info, err := os.Stat(filepath.Join(canonicalDir, ".unpx-staging"))
				if err != nil || !info.IsDir() {
					t.Errorf("collision directory was not preserved: info=%v err=%v", info, err)
				}
			}
			wantHash := hashUpdateFiles(t, files)
			actualHash, err := computeHash(canonicalDir)
			if err != nil {
				t.Fatal(err)
			}
			if actualHash != wantHash {
				t.Errorf("installed hash = %q, want %q", actualHash, wantHash)
			}
			lk, err := lockReadForTest(filepath.Join(proj, "unpx-lock.json"))
			if err != nil {
				t.Fatal(err)
			}
			entry := lk.Skills["pdf"]
			if entry.ComputedHash != wantHash || entry.RemoteHash != wantHash {
				t.Errorf("recorded baselines = local %q remote %q, want %q", entry.ComputedHash, entry.RemoteHash, wantHash)
			}
		})
	}
}

func TestUpdateRejectsLegacySkillPathTraversal(t *testing.T) {
	outside, err := os.MkdirTemp("", "unpx-outside-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(outside) })
	outsideContent := "---\nname: outside\ndescription: must never be read\n---\n"
	if err := os.WriteFile(filepath.Join(outside, "SKILL.md"), []byte(outsideContent), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, fileForm := range []bool{false, true} {
		name := "directory"
		if fileForm {
			name = "file"
		}
		t.Run(name, func(t *testing.T) {
			proj := setupUpdateProject(t, "symlink", []string{"claude-code"})
			canonicalPath := filepath.Join(proj, ".agents", "skills", "pdf", "SKILL.md")
			lockPath := filepath.Join(proj, "unpx-lock.json")
			lk, err := lockReadForTest(lockPath)
			if err != nil {
				t.Fatal(err)
			}
			entry := lk.Skills["pdf"]
			entry.SkillPath = filepath.Join("..", "..", "..", filepath.Base(outside))
			if fileForm {
				entry.SkillPath = filepath.Join(entry.SkillPath, "SKILL.md")
			}
			lk.Skills["pdf"] = entry
			if err := lock.Write(lockPath, lk); err != nil {
				t.Fatal(err)
			}
			srv := fakeRepoServer(t, testSkillMD)
			defer stubFetchClient(srv)()

			var checkOut, checkErr bytes.Buffer
			if code := Main([]string{"check", "-y", "-p"}, &checkOut, &checkErr); code != ExitError {
				t.Fatalf("check exit = %d, stdout = %q, stderr = %q", code, checkOut.String(), checkErr.String())
			}
			if !strings.Contains(checkOut.String(), "failed to check pdf") {
				t.Errorf("traversal was inspected as source content: %q", checkOut.String())
			}

			var out, errOut bytes.Buffer
			if code := Main([]string{"update", "-y", "-p"}, &out, &errOut); code != ExitError {
				t.Fatalf("update exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
			}
			data, err := os.ReadFile(canonicalPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != testSkillMD {
				t.Errorf("outside content replaced canonical skill: %q", data)
			}
			outsideData, err := os.ReadFile(filepath.Join(outside, "SKILL.md"))
			if err != nil {
				t.Fatal(err)
			}
			if string(outsideData) != outsideContent {
				t.Errorf("outside content changed: %q", outsideData)
			}
		})
	}
}

func TestUpdateReportsPerSkillFailureAndContinues(t *testing.T) {
	proj := setupUpdateProject(t, "symlink", []string{"claude-code"})
	brokenStore := filepath.Join(proj, ".agents", "skills", "broken")
	if err := os.MkdirAll(brokenStore, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(brokenStore, "SKILL.md"), []byte(testSkillMD), 0o644); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(proj, "unpx-lock.json")
	lk, err := lockReadForTest(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	baseline := lk.Skills["pdf"].ComputedHash
	lk.Skills["broken"] = lock.Entry{
		Source: "owner/broken", SourceURL: "https://github.com/owner/broken", SourceType: "github",
		ComputedHash: baseline, RemoteHash: baseline,
	}
	if err := lock.Write(lockPath, lk); err != nil {
		t.Fatal(err)
	}
	changed := "---\nname: pdf\ndescription: remote\n---\n\n# remote update\n"
	payload := tarGzForAdd(t, "repo-main", map[string]string{"SKILL.md": changed})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "broken") {
			http.Error(w, "broken source", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(payload)
	}))
	defer srv.Close()
	defer stubFetchClient(srv)()

	var out, errOut bytes.Buffer
	if code := Main([]string{"update", "-y", "-p"}, &out, &errOut); code != ExitError {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), "failed to check broken") {
		t.Errorf("missing per-skill failure: %q", out.String())
	}
	data, err := os.ReadFile(filepath.Join(proj, ".agents", "skills", "pdf", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != changed {
		t.Errorf("independent skill was not updated: %q", data)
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
		t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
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

func TestUpdateCleanAgentCopyFailureRetries(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory permissions are not a deterministic staging failure on Windows")
	}
	proj := setupUpdateProject(t, "copy", []string{"claude-code"})
	agentParent := filepath.Join(proj, ".claude", "skills")
	agentPath := filepath.Join(agentParent, "pdf", "SKILL.md")
	changed := "---\nname: pdf\ndescription: remote\n---\n\n# remote update\n"
	srv := fakeRepoServer(t, changed)
	defer stubFetchClient(srv)()

	if err := os.Chmod(agentParent, 0o500); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := Main([]string{"update", "-y", "-p"}, &out, &errOut); code != ExitError {
		t.Fatalf("failed refresh exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
	}
	if err := os.Chmod(agentParent, 0o755); err != nil {
		t.Fatal(err)
	}
	agent, err := os.ReadFile(agentPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(agent) != testSkillMD {
		t.Fatalf("failed refresh changed old agent bytes: %q", agent)
	}
	lk, err := lockReadForTest(filepath.Join(proj, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if got := lk.Skills["pdf"].ComputedHash; got != hashUpdateContent(t, changed) {
		t.Fatalf("canonical baseline did not advance: %q", got)
	}
	if pending := lk.Skills["pdf"].PendingAgentCopies; len(pending) != 1 || pending[0] != "claude-code" {
		t.Fatalf("failed refresh pending state = %v", pending)
	}
	if got := lk.Skills["pdf"].AgentHashes["claude-code"]; got != hashUpdateContent(t, testSkillMD) {
		t.Fatalf("failed refresh lost expected baseline: %q", got)
	}

	out.Reset()
	errOut.Reset()
	if code := Main([]string{"check", "-y", "-p"}, &out, &errOut); code != ExitError {
		t.Fatalf("pending check exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), "pending agent-copy refresh") {
		t.Errorf("pending check output = %q", out.String())
	}
	lk, err = lockReadForTest(filepath.Join(proj, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if got := lk.Skills["pdf"].AgentHashes["claude-code"]; got != hashUpdateContent(t, testSkillMD) {
		t.Fatalf("check discarded pending baseline: %q", got)
	}

	out.Reset()
	errOut.Reset()
	if code := Main([]string{"update", "-y", "-p"}, &out, &errOut); code != ExitOK {
		t.Fatalf("retry exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
	}
	agent, err = os.ReadFile(agentPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(agent) != changed {
		t.Errorf("retry did not refresh agent copy: %q", agent)
	}
	lk, err = lockReadForTest(filepath.Join(proj, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if got := lk.Skills["pdf"].AgentHashes["claude-code"]; got != hashUpdateContent(t, changed) {
		t.Errorf("retry agent baseline = %q, want %q", got, hashUpdateContent(t, changed))
	}
	if pending := lk.Skills["pdf"].PendingAgentCopies; len(pending) != 0 {
		t.Errorf("successful retry retained pending state: %v", pending)
	}
}

func TestUpdatePendingAgentCopyDetectsEditBeforeRetry(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory permissions are not a deterministic staging failure on Windows")
	}
	proj := setupUpdateProject(t, "copy", []string{"claude-code"})
	agentParent := filepath.Join(proj, ".claude", "skills")
	agentPath := filepath.Join(agentParent, "pdf", "SKILL.md")
	changed := "---\nname: pdf\ndescription: remote\n---\n\n# remote update\n"
	srv := fakeRepoServer(t, changed)
	defer stubFetchClient(srv)()

	if err := os.Chmod(agentParent, 0o500); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := Main([]string{"update", "-y", "-p"}, &out, &errOut); code != ExitError {
		t.Fatalf("failed refresh exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
	}
	if err := os.Chmod(agentParent, 0o755); err != nil {
		t.Fatal(err)
	}
	drifted := "---\nname: pdf\ndescription: user edit after failure\n---\n"
	if err := os.WriteFile(agentPath, []byte(drifted), 0o644); err != nil {
		t.Fatal(err)
	}

	out.Reset()
	errOut.Reset()
	if code := Main([]string{"update", "-y", "-p"}, &out, &errOut); code != ExitUsage {
		t.Fatalf("edited retry exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
	}
	if !strings.Contains(errOut.String(), "pdf@claude-code") {
		t.Errorf("edited retry did not require agent decision: %q", errOut.String())
	}
	out.Reset()
	errOut.Reset()
	if code := Main([]string{"update", "-y", "-p", "--content", "pdf@claude-code=preserve"}, &out, &errOut); code != ExitOK {
		t.Fatalf("preserve exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
	}
	data, err := os.ReadFile(agentPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != drifted {
		t.Errorf("preserve overwrote edited bytes: %q", data)
	}
	lk, err := lockReadForTest(filepath.Join(proj, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	entry := lk.Skills["pdf"]
	if entry.AgentHashes["claude-code"] != hashUpdateContent(t, drifted) || len(entry.PendingAgentCopies) != 0 {
		t.Errorf("preserve final state = %+v", entry)
	}
}

func TestUpdatePendingAgentCopyRetriesAfterRenameFailure(t *testing.T) {
	proj := setupUpdateProject(t, "copy", []string{"claude-code"})
	agentDir := filepath.Join(proj, ".claude", "skills", "pdf")
	changed := "---\nname: pdf\ndescription: remote\n---\n\n# remote update\n"
	srv := fakeRepoServer(t, changed)
	defer stubFetchClient(srv)()

	originalRename := updateAgentCopyRename
	failRename := true
	updateAgentCopyRename = func(oldPath, newPath string) error {
		if failRename {
			return errors.New("injected agent rename failure")
		}
		return originalRename(oldPath, newPath)
	}
	t.Cleanup(func() { updateAgentCopyRename = originalRename })

	var out, errOut bytes.Buffer
	if code := Main([]string{"update", "-y", "-p"}, &out, &errOut); code != ExitError {
		t.Fatalf("rename failure exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
	}
	if _, err := os.Lstat(agentDir); !os.IsNotExist(err) {
		t.Fatalf("post-removal copy still exists (err = %v)", err)
	}
	lk, err := lockReadForTest(filepath.Join(proj, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	entry := lk.Skills["pdf"]
	if len(entry.PendingAgentCopies) != 1 || entry.AgentHashes["claude-code"] != hashUpdateContent(t, testSkillMD) {
		t.Fatalf("rename failure state = %+v", entry)
	}

	failRename = false
	out.Reset()
	errOut.Reset()
	if code := Main([]string{"update", "-y", "-p"}, &out, &errOut); code != ExitOK {
		t.Fatalf("retry exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
	}
	data, err := os.ReadFile(filepath.Join(agentDir, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != changed {
		t.Errorf("retry content = %q", data)
	}
	lk, err = lockReadForTest(filepath.Join(proj, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	entry = lk.Skills["pdf"]
	if entry.AgentHashes["claude-code"] != hashUpdateContent(t, changed) || len(entry.PendingAgentCopies) != 0 {
		t.Errorf("retry final state = %+v", entry)
	}
}

func TestUpdateExplicitAgentReplaceRetriesAfterRenameFailure(t *testing.T) {
	proj := setupUpdateProject(t, "copy", []string{"claude-code"})
	agentDir := filepath.Join(proj, ".claude", "skills", "pdf")
	drifted := "---\nname: pdf\ndescription: agent local\n---\n"
	if err := os.WriteFile(filepath.Join(agentDir, "SKILL.md"), []byte(drifted), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := fakeRepoServer(t, testSkillMD)
	defer stubFetchClient(srv)()

	originalRename := updateAgentCopyRename
	failRename := true
	updateAgentCopyRename = func(oldPath, newPath string) error {
		if failRename {
			return errors.New("injected explicit agent rename failure")
		}
		return originalRename(oldPath, newPath)
	}
	t.Cleanup(func() { updateAgentCopyRename = originalRename })

	var out, errOut bytes.Buffer
	code := Main([]string{"update", "-y", "-p", "--content", "pdf@claude-code=replace"}, &out, &errOut)
	if code != ExitError {
		t.Fatalf("rename failure exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
	}
	if _, err := os.Lstat(agentDir); !os.IsNotExist(err) {
		t.Fatalf("post-removal copy still exists (err = %v)", err)
	}
	lk, err := lockReadForTest(filepath.Join(proj, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	entry := lk.Skills["pdf"]
	if len(entry.PendingAgentCopies) != 1 || entry.PendingAgentCopies[0] != "claude-code" {
		t.Fatalf("explicit replacement pending state = %v", entry.PendingAgentCopies)
	}
	if got := entry.AgentHashes["claude-code"]; got != hashUpdateContent(t, drifted) {
		t.Fatalf("explicit replacement expected baseline = %q, want %q", got, hashUpdateContent(t, drifted))
	}

	failRename = false
	out.Reset()
	errOut.Reset()
	if code := Main([]string{"update", "-y", "-p"}, &out, &errOut); code != ExitOK {
		t.Fatalf("retry exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
	}
	data, err := os.ReadFile(filepath.Join(agentDir, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != testSkillMD {
		t.Errorf("retry content = %q", data)
	}
	lk, err = lockReadForTest(filepath.Join(proj, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	entry = lk.Skills["pdf"]
	if entry.AgentHashes["claude-code"] != hashUpdateContent(t, testSkillMD) || len(entry.PendingAgentCopies) != 0 {
		t.Errorf("retry final state = %+v", entry)
	}
}

func TestUpdateCanonicalReplacementRepairsAgentLinks(t *testing.T) {
	for _, dangling := range []bool{false, true} {
		name := "missing link"
		if dangling {
			name = "dangling link"
		}
		t.Run(name, func(t *testing.T) {
			proj := setupUpdateProject(t, "symlink", []string{"claude-code"})
			agentPath := filepath.Join(proj, ".claude", "skills", "pdf")
			if err := os.Remove(agentPath); err != nil {
				t.Fatal(err)
			}
			if dangling {
				if err := os.Symlink(filepath.Join(proj, ".agents", "skills", "gone"), agentPath); err != nil {
					t.Fatal(err)
				}
			}
			changed := "---\nname: pdf\ndescription: remote\n---\n\n# remote update\n"
			srv := fakeRepoServer(t, changed)
			defer stubFetchClient(srv)()

			var out, errOut bytes.Buffer
			if code := Main([]string{"update", "-y", "-p"}, &out, &errOut); code != ExitOK {
				t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
			}
			data, err := os.ReadFile(filepath.Join(agentPath, "SKILL.md"))
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != changed {
				t.Errorf("repaired agent content = %q", data)
			}
			info, err := os.Lstat(agentPath)
			if err != nil {
				t.Fatal(err)
			}
			if runtime.GOOS != "windows" && info.Mode()&os.ModeSymlink == 0 {
				t.Errorf("repaired installation mode = %v, want link", info.Mode())
			}
			lk, err := lockReadForTest(filepath.Join(proj, "unpx-lock.json"))
			if err != nil {
				t.Fatal(err)
			}
			if len(lk.Skills["pdf"].AgentHashes) != 0 {
				t.Errorf("link received agent hashes: %+v", lk.Skills["pdf"].AgentHashes)
			}
		})
	}
}

func TestUpdateLinkRepairRetriesAfterInstallFailure(t *testing.T) {
	proj := setupUpdateProject(t, "symlink", []string{"claude-code"})
	agentPath := filepath.Join(proj, ".claude", "skills", "pdf")
	if err := os.Remove(agentPath); err != nil {
		t.Fatal(err)
	}
	changed := "---\nname: pdf\ndescription: remote\n---\n\n# remote update\n"
	srv := fakeRepoServer(t, changed)
	defer stubFetchClient(srv)()

	originalInstall := updateAgentLinkInstall
	failInstall := true
	updateAgentLinkInstall = func(src, canonicalDir, agentDir string, mode link.Mode) (*link.Result, error) {
		if failInstall {
			return nil, errors.New("injected link install failure")
		}
		return originalInstall(src, canonicalDir, agentDir, mode)
	}
	t.Cleanup(func() { updateAgentLinkInstall = originalInstall })

	var out, errOut bytes.Buffer
	if code := Main([]string{"update", "-y", "-p"}, &out, &errOut); code != ExitError {
		t.Fatalf("link failure exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
	}
	lk, err := lockReadForTest(filepath.Join(proj, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if pending := lk.Skills["pdf"].PendingAgentLinks; len(pending) != 1 || pending[0] != "claude-code" {
		t.Fatalf("link failure pending state = %v", pending)
	}

	failInstall = false
	out.Reset()
	errOut.Reset()
	if code := Main([]string{"update", "-y", "-p"}, &out, &errOut); code != ExitOK {
		t.Fatalf("link retry exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
	}
	if strings.Contains(out.String(), "Updating pdf…") {
		t.Errorf("retry replaced canonical content again: %q", out.String())
	}
	data, err := os.ReadFile(filepath.Join(agentPath, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != changed {
		t.Errorf("link retry content = %q", data)
	}
	lk, err = lockReadForTest(filepath.Join(proj, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if pending := lk.Skills["pdf"].PendingAgentLinks; len(pending) != 0 {
		t.Errorf("link retry retained pending state: %v", pending)
	}
}

func TestUpdateLinkRepairRecordsCopyFallbackHash(t *testing.T) {
	proj := setupUpdateProject(t, "symlink", []string{"claude-code"})
	agentPath := filepath.Join(proj, ".claude", "skills", "pdf")
	if err := os.Remove(agentPath); err != nil {
		t.Fatal(err)
	}
	changed := "---\nname: pdf\ndescription: remote\n---\n\n# remote update\n"
	payload := tarGzForAdd(t, "repo-main", map[string]string{
		"SKILL.md":                  changed,
		"node_modules/pkg/index.js": "excluded from agent copies",
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer srv.Close()
	defer stubFetchClient(srv)()

	originalInstall := updateAgentLinkInstall
	updateAgentLinkInstall = func(src, canonicalDir, agentDir string, _ link.Mode) (*link.Result, error) {
		result, err := originalInstall(src, canonicalDir, agentDir, link.ModeCopy)
		if result != nil {
			result.LinkFailed = true
		}
		return result, err
	}
	t.Cleanup(func() { updateAgentLinkInstall = originalInstall })

	var out, errOut bytes.Buffer
	if code := Main([]string{"update", "-y", "-p"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
	}
	info, err := os.Lstat(agentPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		t.Fatal("fallback remained a link")
	}
	if _, err := os.Stat(filepath.Join(agentPath, "node_modules")); !os.IsNotExist(err) {
		t.Errorf("fallback copied excluded content (err = %v)", err)
	}
	lk, err := lockReadForTest(filepath.Join(proj, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	entry := lk.Skills["pdf"]
	if got := entry.AgentHashes["claude-code"]; got != hashUpdateContent(t, changed) {
		t.Errorf("fallback agent hash = %q, want %q", got, hashUpdateContent(t, changed))
	}
	wantCanonical := hashUpdateFiles(t, map[string]string{"SKILL.md": changed, "node_modules/pkg/index.js": "excluded from agent copies"})
	if entry.ComputedHash != wantCanonical || entry.ComputedHash == entry.AgentHashes["claude-code"] {
		t.Errorf("fallback canonical/agent hashes = %+v", entry)
	}
}

func TestCheckReportsIndependentAgentCopyDrift(t *testing.T) {
	proj := setupUpdateProject(t, "copy", []string{"claude-code"})
	agentPath := filepath.Join(proj, ".claude", "skills", "pdf", "SKILL.md")
	drifted := "---\nname: pdf\ndescription: agent local\n---\n"
	if err := os.WriteFile(agentPath, []byte(drifted), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := fakeRepoServer(t, testSkillMD)
	defer stubFetchClient(srv)()

	var out, errOut bytes.Buffer
	if code := Main([]string{"check", "-y", "-p"}, &out, &errOut); code != ExitError {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), "pdf@claude-code") || !strings.Contains(out.String(), "agent-copy drift") {
		t.Errorf("agent drift output = %q", out.String())
	}
	data, err := os.ReadFile(agentPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != drifted {
		t.Errorf("check changed agent copy: %q", data)
	}
}

func TestCheckRemovesLinkedAgentBaseline(t *testing.T) {
	proj := setupUpdateProject(t, "symlink", []string{"claude-code"})
	lockPath := filepath.Join(proj, "unpx-lock.json")
	lk, err := lockReadForTest(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	entry := lk.Skills["pdf"]
	entry.AgentHashes = map[string]string{"claude-code": entry.ComputedHash}
	lk.Skills["pdf"] = entry
	if err := lock.Write(lockPath, lk); err != nil {
		t.Fatal(err)
	}
	srv := fakeRepoServer(t, testSkillMD)
	defer stubFetchClient(srv)()

	var out, errOut bytes.Buffer
	if code := Main([]string{"check", "-y", "-p"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
	}
	lk, err = lockReadForTest(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(lk.Skills["pdf"].AgentHashes) != 0 {
		t.Errorf("linked installation retained agent hashes: %+v", lk.Skills["pdf"].AgentHashes)
	}
}

func TestUpdateYesDoesNotOverwriteDriftedAgentCopy(t *testing.T) {
	proj := setupUpdateProject(t, "copy", []string{"claude-code"})
	agentPath := filepath.Join(proj, ".claude", "skills", "pdf", "SKILL.md")
	drifted := "---\nname: pdf\ndescription: agent local\n---\n"
	if err := os.WriteFile(agentPath, []byte(drifted), 0o644); err != nil {
		t.Fatal(err)
	}
	changed := "---\nname: pdf\ndescription: remote\n---\n\n# remote update\n"
	srv := fakeRepoServer(t, changed)
	defer stubFetchClient(srv)()

	var out, errOut bytes.Buffer
	if code := Main([]string{"update", "-y", "-p"}, &out, &errOut); code != ExitUsage {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
	}
	if !strings.Contains(errOut.String(), "pdf@claude-code") {
		t.Errorf("missing agent-qualified requirement: %q", errOut.String())
	}
	canonical, err := os.ReadFile(filepath.Join(proj, ".agents", "skills", "pdf", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	agent, err := os.ReadFile(agentPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(canonical) != testSkillMD || string(agent) != drifted {
		t.Errorf("unresolved update mutated content: canonical=%q agent=%q", canonical, agent)
	}
}

func TestUpdateAgentCopyResolutions(t *testing.T) {
	driftedAgent := "---\nname: pdf\ndescription: agent local\n---\n"
	changedRemote := "---\nname: pdf\ndescription: remote\n---\n\n# remote update\n"
	t.Run("preserve during canonical replacement", func(t *testing.T) {
		proj := setupUpdateProject(t, "copy", []string{"claude-code"})
		agentPath := filepath.Join(proj, ".claude", "skills", "pdf", "SKILL.md")
		if err := os.WriteFile(agentPath, []byte(driftedAgent), 0o644); err != nil {
			t.Fatal(err)
		}
		srv := fakeRepoServer(t, changedRemote)
		defer stubFetchClient(srv)()

		var out, errOut bytes.Buffer
		code := Main([]string{"update", "-y", "-p", "--content", "pdf@claude-code=preserve"}, &out, &errOut)
		if code != ExitOK {
			t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
		}
		canonical, err := os.ReadFile(filepath.Join(proj, ".agents", "skills", "pdf", "SKILL.md"))
		if err != nil {
			t.Fatal(err)
		}
		agent, err := os.ReadFile(agentPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(canonical) != changedRemote || string(agent) != driftedAgent {
			t.Errorf("preserve results: canonical=%q agent=%q", canonical, agent)
		}
		lk, err := lockReadForTest(filepath.Join(proj, "unpx-lock.json"))
		if err != nil {
			t.Fatal(err)
		}
		if got := lk.Skills["pdf"].AgentHashes["claude-code"]; got != hashUpdateContent(t, driftedAgent) {
			t.Errorf("preserved agent baseline = %q", got)
		}
	})

	t.Run("replace uses preserved canonical content", func(t *testing.T) {
		proj := setupUpdateProject(t, "copy", []string{"claude-code"})
		canonicalPath := filepath.Join(proj, ".agents", "skills", "pdf", "SKILL.md")
		preservedCanonical := "---\nname: pdf\ndescription: canonical local\n---\n"
		if err := os.WriteFile(canonicalPath, []byte(preservedCanonical), 0o644); err != nil {
			t.Fatal(err)
		}
		agentPath := filepath.Join(proj, ".claude", "skills", "pdf", "SKILL.md")
		if err := os.WriteFile(agentPath, []byte(driftedAgent), 0o644); err != nil {
			t.Fatal(err)
		}
		srv := fakeRepoServer(t, changedRemote)
		defer stubFetchClient(srv)()

		var out, errOut bytes.Buffer
		code := Main([]string{"update", "-y", "-p", "--content", "pdf=preserve", "--content", "pdf@claude-code=replace"}, &out, &errOut)
		if code != ExitOK {
			t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
		}
		canonical, err := os.ReadFile(canonicalPath)
		if err != nil {
			t.Fatal(err)
		}
		agent, err := os.ReadFile(agentPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(canonical) != preservedCanonical || string(agent) != preservedCanonical {
			t.Errorf("replace results: canonical=%q agent=%q", canonical, agent)
		}
		lk, err := lockReadForTest(filepath.Join(proj, "unpx-lock.json"))
		if err != nil {
			t.Fatal(err)
		}
		entry := lk.Skills["pdf"]
		if entry.ComputedHash != hashUpdateContent(t, preservedCanonical) || entry.RemoteHash != hashUpdateContent(t, changedRemote) {
			t.Errorf("preserved canonical baselines = %+v", entry)
		}
		if entry.AgentHashes["claude-code"] != hashUpdateContent(t, preservedCanonical) {
			t.Errorf("replaced agent baseline = %+v", entry.AgentHashes)
		}
	})
}

func TestUpdateInteractiveAgentCopyResolution(t *testing.T) {
	proj := setupUpdateProject(t, "copy", []string{"claude-code"})
	agentPath := filepath.Join(proj, ".claude", "skills", "pdf", "SKILL.md")
	drifted := "---\nname: pdf\ndescription: agent local\n---\n"
	if err := os.WriteFile(agentPath, []byte(drifted), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := fakeRepoServer(t, testSkillMD)
	defer stubFetchClient(srv)()
	useFakeAdoptInteraction(t, &fakeAdoptPicker{scope: "preserve"})

	var out, errOut bytes.Buffer
	if code := Main([]string{"update", "-y", "-p"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
	}
	data, err := os.ReadFile(agentPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != drifted {
		t.Errorf("interactive preserve changed agent copy: %q", data)
	}
}

func TestUpdateAgentCopyKeyValidation(t *testing.T) {
	drifted := "---\nname: pdf\ndescription: agent local\n---\n"
	tests := []struct {
		name    string
		drift   bool
		args    []string
		wantErr string
	}{
		{name: "unknown agent", drift: true, args: []string{"--content", "ghost@claude-code=preserve"}, wantErr: "unknown skill key"},
		{name: "duplicate qualified alias", drift: true, args: []string{"--content", "pdf@claude-code=preserve", "--content", "project:pdf@claude-code=replace"}, wantErr: "duplicate --content assignment"},
		{name: "inapplicable clean copy", args: []string{"--content", "pdf@claude-code=preserve"}, wantErr: "not applicable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			proj := setupUpdateProject(t, "copy", []string{"claude-code"})
			agentPath := filepath.Join(proj, ".claude", "skills", "pdf", "SKILL.md")
			if tt.drift {
				if err := os.WriteFile(agentPath, []byte(drifted), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			srv := fakeRepoServer(t, testSkillMD)
			defer stubFetchClient(srv)()
			args := append([]string{"update", "-y", "-p"}, tt.args...)

			var out, errOut bytes.Buffer
			if code := Main(args, &out, &errOut); code != ExitUsage {
				t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
			}
			if !strings.Contains(errOut.String(), tt.wantErr) {
				t.Errorf("stderr = %q, want %q", errOut.String(), tt.wantErr)
			}
		})
	}
}

func TestUpdateUnresolvedAgentCopyBaselines(t *testing.T) {
	drifted := "---\nname: pdf\ndescription: agent local\n---\n"
	clearBaseline := func(t *testing.T, proj string) {
		t.Helper()
		lockPath := filepath.Join(proj, "unpx-lock.json")
		lk, err := lockReadForTest(lockPath)
		if err != nil {
			t.Fatal(err)
		}
		entry := lk.Skills["pdf"]
		entry.AgentHashes = nil
		lk.Skills["pdf"] = entry
		if err := lock.Write(lockPath, lk); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("matching copy reconciles", func(t *testing.T) {
		proj := setupUpdateProject(t, "copy", []string{"claude-code"})
		clearBaseline(t, proj)
		srv := fakeRepoServer(t, testSkillMD)
		defer stubFetchClient(srv)()
		var out, errOut bytes.Buffer
		if code := Main([]string{"check", "-y", "-p"}, &out, &errOut); code != ExitOK {
			t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
		}
		lk, err := lockReadForTest(filepath.Join(proj, "unpx-lock.json"))
		if err != nil {
			t.Fatal(err)
		}
		if got := lk.Skills["pdf"].AgentHashes["claude-code"]; got != hashUpdateContent(t, testSkillMD) {
			t.Errorf("reconciled agent baseline = %q", got)
		}
	})
	t.Run("different copy requires agent resolution", func(t *testing.T) {
		proj := setupUpdateProject(t, "copy", []string{"claude-code"})
		clearBaseline(t, proj)
		agentPath := filepath.Join(proj, ".claude", "skills", "pdf", "SKILL.md")
		if err := os.WriteFile(agentPath, []byte(drifted), 0o644); err != nil {
			t.Fatal(err)
		}
		srv := fakeRepoServer(t, testSkillMD)
		defer stubFetchClient(srv)()
		var out, errOut bytes.Buffer
		if code := Main([]string{"check", "-y", "-p"}, &out, &errOut); code != ExitError {
			t.Fatalf("check exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
		}
		if !strings.Contains(out.String(), "unresolved agent-copy baseline") {
			t.Errorf("check output = %q", out.String())
		}
		out.Reset()
		errOut.Reset()
		if code := Main([]string{"update", "-y", "-p", "--content", "pdf@claude-code=preserve"}, &out, &errOut); code != ExitOK {
			t.Fatalf("update exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
		}
		lk, err := lockReadForTest(filepath.Join(proj, "unpx-lock.json"))
		if err != nil {
			t.Fatal(err)
		}
		if got := lk.Skills["pdf"].AgentHashes["claude-code"]; got != hashUpdateContent(t, drifted) {
			t.Errorf("preserved unresolved baseline = %q", got)
		}
	})
	t.Run("unavailable copy fails loudly", func(t *testing.T) {
		proj := setupUpdateProject(t, "copy", []string{"claude-code"})
		clearBaseline(t, proj)
		if err := os.RemoveAll(filepath.Join(proj, ".claude", "skills", "pdf")); err != nil {
			t.Fatal(err)
		}
		srv := fakeRepoServer(t, testSkillMD)
		defer stubFetchClient(srv)()
		var out, errOut bytes.Buffer
		if code := Main([]string{"check", "-y", "-p"}, &out, &errOut); code != ExitError {
			t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
		}
		if !strings.Contains(out.String(), "unavailable") {
			t.Errorf("unavailable output = %q", out.String())
		}
	})
}

func TestCheckReportsCanonicalAndAgentCopyDriftSeparately(t *testing.T) {
	proj := setupUpdateProject(t, "copy", []string{"claude-code"})
	canonicalPath := filepath.Join(proj, ".agents", "skills", "pdf", "SKILL.md")
	canonicalDrift := "---\nname: pdf\ndescription: canonical local\n---\n"
	agentDrift := "---\nname: pdf\ndescription: agent local\n---\n"
	if err := os.WriteFile(canonicalPath, []byte(canonicalDrift), 0o644); err != nil {
		t.Fatal(err)
	}
	agentPath := filepath.Join(proj, ".claude", "skills", "pdf", "SKILL.md")
	if err := os.WriteFile(agentPath, []byte(agentDrift), 0o644); err != nil {
		t.Fatal(err)
	}
	changed := "---\nname: pdf\ndescription: remote\n---\n\n# remote update\n"
	srv := fakeRepoServer(t, changed)
	defer stubFetchClient(srv)()

	var out, errOut bytes.Buffer
	if code := Main([]string{"check", "-y", "-p"}, &out, &errOut); code != ExitError {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), "content conflict") || !strings.Contains(out.String(), "agent-copy drift") {
		t.Errorf("combined drift output = %q", out.String())
	}
	if !strings.Contains(out.String(), "1 skill(s) can be updated") {
		t.Errorf("combined drift count = %q", out.String())
	}
}

func TestUpdateAgentCopyKeysAcrossScopes(t *testing.T) {
	isolateGlobal(t)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	proj := setupUpdateProject(t, "copy", []string{"claude-code"})
	_, globalAgentPath := setupUpdateGlobalCopy(t, testSkillMD)
	projectAgentPath := filepath.Join(proj, ".claude", "skills", "pdf", "SKILL.md")
	projectDrift := "---\nname: pdf\ndescription: project agent\n---\n"
	globalDrift := "---\nname: pdf\ndescription: global agent\n---\n"
	if err := os.WriteFile(projectAgentPath, []byte(projectDrift), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(globalAgentPath, []byte(globalDrift), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := fakeRepoServer(t, testSkillMD)
	defer stubFetchClient(srv)()

	var out, errOut bytes.Buffer
	code := Main([]string{"update", "-y", "-g", "-p", "--content", "pdf@claude-code=preserve"}, &out, &errOut)
	if code != ExitUsage || !strings.Contains(errOut.String(), "ambiguous") {
		t.Fatalf("bare key exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
	}
	out.Reset()
	errOut.Reset()
	code = Main([]string{"update", "-y", "-g", "-p", "--content", "project:pdf@claude-code=preserve", "--content", "global:pdf@claude-code=replace"}, &out, &errOut)
	if code != ExitOK {
		t.Fatalf("qualified keys exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
	}
	projectData, err := os.ReadFile(projectAgentPath)
	if err != nil {
		t.Fatal(err)
	}
	globalData, err := os.ReadFile(globalAgentPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(projectData) != projectDrift || string(globalData) != testSkillMD {
		t.Errorf("scope resolutions: project=%q global=%q", projectData, globalData)
	}
}

func TestCheckJunctionHasNoAgentBaseline(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("junctions require Windows")
	}
	proj := setupUpdateProject(t, "copy", []string{"claude-code"})
	store := filepath.Join(proj, ".agents", "skills", "pdf")
	target := filepath.Join(proj, ".claude", "skills", "pdf")
	if err := os.RemoveAll(target); err != nil {
		t.Fatal(err)
	}
	res, err := link.Install(store, store, target, link.ModeSymlink)
	if err != nil {
		t.Fatal(err)
	}
	if res.Mode != link.ModeJunction {
		t.Fatalf("mode = %q, want junction", res.Mode)
	}
	lockPath := filepath.Join(proj, "unpx-lock.json")
	lk, err := lockReadForTest(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	entry := lk.Skills["pdf"]
	entry.Mode = lock.ModeJunction
	lk.Skills["pdf"] = entry
	if err := lock.Write(lockPath, lk); err != nil {
		t.Fatal(err)
	}
	srv := fakeRepoServer(t, testSkillMD)
	defer stubFetchClient(srv)()

	var out, errOut bytes.Buffer
	if code := Main([]string{"check", "-y", "-p"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
	}
	lk, err = lockReadForTest(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(lk.Skills["pdf"].AgentHashes) != 0 {
		t.Errorf("junction retained agent hashes: %+v", lk.Skills["pdf"].AgentHashes)
	}
}

func TestCheckRepairsMovedProjectJunction(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("junctions require Windows")
	}
	proj := setupUpdateProject(t, "copy", []string{"claude-code"})
	store := filepath.Join(proj, ".agents", "skills", "pdf")
	target := filepath.Join(proj, ".claude", "skills", "pdf")
	if err := os.RemoveAll(target); err != nil {
		t.Fatal(err)
	}
	res, err := link.Install(store, store, target, link.ModeSymlink)
	if err != nil {
		t.Fatal(err)
	}
	if res.Mode != link.ModeJunction {
		t.Fatalf("mode = %q, want junction", res.Mode)
	}
	lockPath := filepath.Join(proj, "unpx-lock.json")
	lk, err := lockReadForTest(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	entry := lk.Skills["pdf"]
	entry.Mode = lock.ModeJunction
	lk.Skills["pdf"] = entry
	if err := lock.Write(lockPath, lk); err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(filepath.Dir(proj)); err != nil {
		t.Fatal(err)
	}
	moved := proj + "-moved"
	if err := os.Rename(proj, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(moved); err != nil {
		t.Fatal(err)
	}
	srv := fakeRepoServer(t, testSkillMD)
	defer stubFetchClient(srv)()

	var out, errOut bytes.Buffer
	if code := Main([]string{"check", "-y", "-p"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
	}
	movedTarget := filepath.Join(moved, ".claude", "skills", "pdf", "SKILL.md")
	if _, err := os.Stat(movedTarget); err != nil {
		t.Errorf("moved junction was not repaired: %v", err)
	}
	lk, err = lockReadForTest(filepath.Join(moved, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(lk.Skills["pdf"].AgentHashes) != 0 {
		t.Errorf("junction retained agent hashes: %+v", lk.Skills["pdf"].AgentHashes)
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
		t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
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

// TestCheckStagingOwnershipAndCompleteness verifies a staging-like name is
// never enough evidence for deletion.
func TestCheckStagingOwnershipAndCompleteness(t *testing.T) {
	proj := setupUpdateProject(t, "symlink", []string{"claude-code"})
	store := filepath.Join(proj, ".agents", "skills")
	const marker = "unpx:incomplete-staging:v1\n"

	valid := filepath.Join(store, ".staging-valid")
	if err := os.MkdirAll(valid, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(valid, "SKILL.md"), []byte(testSkillMD), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(valid+".unpx-staging", []byte(marker), 0o600); err != nil {
		t.Fatal(err)
	}

	upstream := filepath.Join(store, ".staging-upstream")
	if err := os.MkdirAll(upstream, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(upstream+".unpx-staging", []byte(marker), 0o600); err != nil {
		t.Fatal(err)
	}
	up := `{"version":2,"skills":{".staging-upstream":{"source":"owner/repo","sourceType":"github","computedHash":"abc"}}}`
	if err := os.WriteFile(filepath.Join(proj, "skills-lock.json"), []byte(up), 0o644); err != nil {
		t.Fatal(err)
	}

	user := filepath.Join(store, ".staging-user")
	if err := os.MkdirAll(user, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(user, "partial"), []byte("user data"), 0o644); err != nil {
		t.Fatal(err)
	}

	incomplete := filepath.Join(store, ".staging-unpx")
	if err := os.MkdirAll(incomplete, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(incomplete+".unpx-staging", []byte(marker), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(incomplete, "partial"), []byte("interrupted copy"), 0o644); err != nil {
		t.Fatal(err)
	}

	srv := fakeRepoServer(t, testSkillMD)
	defer stubFetchClient(srv)()

	var out, errOut bytes.Buffer
	if code := Main([]string{"check", "-y", "-p"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
	}
	for _, preserved := range []string{valid, upstream, user} {
		if _, err := os.Stat(preserved); err != nil {
			t.Errorf("check removed protected staging path %s: %v", preserved, err)
		}
	}
	if _, err := os.Stat(incomplete); !os.IsNotExist(err) {
		t.Errorf("provably unpx-owned incomplete artifact still present (err = %v)", err)
	}
	if _, err := os.Stat(incomplete + ".unpx-staging"); !os.IsNotExist(err) {
		t.Errorf("incomplete artifact metadata still present (err = %v)", err)
	}
}

func TestCheckAgentStagingOwnershipAndCompleteness(t *testing.T) {
	proj := setupUpdateProject(t, "copy", []string{"claude-code"})
	agentParent := filepath.Join(proj, ".claude", "skills")
	const marker = "unpx:incomplete-staging:v1\n"

	valid := filepath.Join(agentParent, ".staging-valid")
	if err := os.MkdirAll(valid, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(valid, "SKILL.md"), []byte(testSkillMD), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(valid+".unpx-staging", []byte(marker), 0o600); err != nil {
		t.Fatal(err)
	}

	upstream := filepath.Join(agentParent, ".staging-upstream")
	if err := os.MkdirAll(upstream, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(upstream+".unpx-staging", []byte(marker), 0o600); err != nil {
		t.Fatal(err)
	}
	up := `{"version":2,"skills":{".staging-upstream":{"source":"owner/repo","sourceType":"github","computedHash":"abc"}}}`
	if err := os.WriteFile(filepath.Join(proj, "skills-lock.json"), []byte(up), 0o644); err != nil {
		t.Fatal(err)
	}

	user := filepath.Join(agentParent, ".staging-user")
	if err := os.MkdirAll(user, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(user, "partial"), []byte("user data"), 0o644); err != nil {
		t.Fatal(err)
	}

	incomplete := filepath.Join(agentParent, ".staging-unpx")
	if err := os.MkdirAll(incomplete, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(incomplete+".unpx-staging", []byte(marker), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(incomplete, "partial"), []byte("interrupted copy"), 0o644); err != nil {
		t.Fatal(err)
	}

	srv := fakeRepoServer(t, testSkillMD)
	defer stubFetchClient(srv)()

	var out, errOut bytes.Buffer
	if code := Main([]string{"check", "-y", "-p"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
	}
	for _, preserved := range []string{valid, upstream, user} {
		if _, err := os.Stat(preserved); err != nil {
			t.Errorf("check removed protected agent staging path %s: %v", preserved, err)
		}
	}
	if _, err := os.Stat(incomplete); !os.IsNotExist(err) {
		t.Errorf("owned incomplete agent staging still present (err = %v)", err)
	}
	if _, err := os.Stat(incomplete + ".unpx-staging"); !os.IsNotExist(err) {
		t.Errorf("agent staging metadata still present (err = %v)", err)
	}
}

// TestCheckKeepsCanonicalUntrackedSkill verifies check preserves valid
// canonical user content that has no ownership record.
func TestCheckKeepsCanonicalUntrackedSkill(t *testing.T) {
	proj := setupUpdateProject(t, "symlink", []string{"claude-code"})
	untracked := filepath.Join(proj, ".agents", "skills", "untracked")
	if err := os.MkdirAll(untracked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(untracked, "SKILL.md"), []byte(testSkillMD), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := fakeRepoServer(t, testSkillMD)
	defer stubFetchClient(srv)()

	var out, errOut bytes.Buffer
	if code := Main([]string{"check", "-y", "-p"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	if _, err := os.Stat(filepath.Join(untracked, "SKILL.md")); err != nil {
		t.Errorf("check removed canonical untracked skill: %v", err)
	}
	if strings.Contains(out.String(), "removing stray untracked") {
		t.Errorf("canonical untracked skill reported as stray: %q", out.String())
	}
}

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
func TestCheckDistinguishesCanonicalDriftStates(t *testing.T) {
	drifted := "---\nname: pdf\ndescription: local\n---\n\n# local edits\n"
	changed := "---\nname: pdf\ndescription: remote\n---\n\n# remote update\n"
	tests := []struct {
		name              string
		canonical         string
		remote            string
		preservedBaseline bool
		wantState         string
		wantExit          int
	}{
		{name: "remote update", canonical: testSkillMD, remote: changed, wantState: "remote update", wantExit: ExitError},
		{name: "local drift", canonical: drifted, remote: testSkillMD, wantState: "local drift", wantExit: ExitError},
		{name: "content conflict", canonical: drifted, remote: changed, wantState: "content conflict", wantExit: ExitError},
		{name: "preserved local current", canonical: drifted, remote: testSkillMD, preservedBaseline: true, wantExit: ExitOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			proj := setupUpdateProject(t, "symlink", []string{"claude-code"})
			canonicalPath := filepath.Join(proj, ".agents", "skills", "pdf", "SKILL.md")
			if err := os.WriteFile(canonicalPath, []byte(tt.canonical), 0o644); err != nil {
				t.Fatal(err)
			}
			if tt.preservedBaseline {
				localHash, err := computeHash(filepath.Dir(canonicalPath))
				if err != nil {
					t.Fatal(err)
				}
				setUpdateBaselines(t, proj, localHash, hashUpdateContent(t, tt.remote))
			}
			srv := fakeRepoServer(t, tt.remote)
			defer stubFetchClient(srv)()

			var out, errOut bytes.Buffer
			code := Main([]string{"check", "-y", "-p"}, &out, &errOut)
			if code != tt.wantExit {
				t.Fatalf("exit = %d, want %d, stdout = %q, stderr = %q", code, tt.wantExit, out.String(), errOut.String())
			}
			if tt.wantState != "" && !strings.Contains(out.String(), tt.wantState) {
				t.Errorf("stdout = %q, want state %q", out.String(), tt.wantState)
			}
			data, err := os.ReadFile(canonicalPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != tt.canonical {
				t.Errorf("check changed canonical content: %q", data)
			}
		})
	}
}

func TestCheckReconcilesUnresolvedBaselines(t *testing.T) {
	drifted := "---\nname: pdf\ndescription: local\n---\n\n# local edits\n"
	tests := []struct {
		name          string
		canonical     string
		missing       bool
		wantState     string
		wantExit      int
		wantReconcile bool
	}{
		{name: "equal content", canonical: testSkillMD, wantExit: ExitOK, wantReconcile: true},
		{name: "different content", canonical: drifted, wantState: "unresolved baseline", wantExit: ExitError},
		{name: "unavailable canonical content", canonical: testSkillMD, missing: true, wantState: "failed to check", wantExit: ExitError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			proj := setupUpdateProject(t, "symlink", []string{"claude-code"})
			setUpdateBaselines(t, proj, "", "")
			canonicalPath := filepath.Join(proj, ".agents", "skills", "pdf", "SKILL.md")
			if tt.missing {
				if err := os.RemoveAll(filepath.Dir(canonicalPath)); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(canonicalPath, []byte(tt.canonical), 0o644); err != nil {
				t.Fatal(err)
			}
			srv := fakeRepoServer(t, testSkillMD)
			defer stubFetchClient(srv)()

			var out, errOut bytes.Buffer
			code := Main([]string{"check", "-y", "-p"}, &out, &errOut)
			if code != tt.wantExit {
				t.Fatalf("exit = %d, want %d, stdout = %q, stderr = %q", code, tt.wantExit, out.String(), errOut.String())
			}
			if tt.wantState != "" && !strings.Contains(out.String(), tt.wantState) {
				t.Errorf("stdout = %q, want %q", out.String(), tt.wantState)
			}
			lk, err := lockReadForTest(filepath.Join(proj, "unpx-lock.json"))
			if err != nil {
				t.Fatal(err)
			}
			entry := lk.Skills["pdf"]
			if tt.wantReconcile {
				want := hashUpdateContent(t, testSkillMD)
				if entry.ComputedHash != want || entry.RemoteHash != want {
					t.Errorf("reconciled baselines = local %q remote %q, want %q", entry.ComputedHash, entry.RemoteHash, want)
				}
			} else if entry.ComputedHash != "" || entry.RemoteHash != "" {
				t.Errorf("unresolved baselines were invented: %+v", entry)
			}
		})
	}
}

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
