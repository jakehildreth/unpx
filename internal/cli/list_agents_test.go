package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func isolateListGlobalEnvironment(t *testing.T, home string) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "xdg-state"))
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("HERMES_HOME", "")
}

func TestListGlobalDefaultEnvironmentDirectories(t *testing.T) {
	tests := []struct {
		name  string
		agent string
		dir   string
	}{
		{name: "Claude default", agent: "claude-code", dir: ".claude"},
		{name: "Hermes default", agent: "hermes-agent", dir: ".hermes"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			isolateListGlobalEnvironment(t, home)
			writeInventorySkill(t, filepath.Join(home, tt.dir, "skills"), "default-skill")
			chdir(t, t.TempDir())

			var out, errOut bytes.Buffer
			if code := Main([]string{"list", "--global", "--json"}, &out, &errOut); code != ExitOK {
				t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
			}
			var rows []map[string]any
			if err := json.Unmarshal(out.Bytes(), &rows); err != nil {
				t.Fatal(err)
			}
			if len(rows) != 1 || rows[0]["name"] != "default-skill" {
				t.Fatalf("rows = %s, want default %s discovery", out.String(), tt.agent)
			}
			wantPath := filepath.Join(home, tt.dir, "skills", "default-skill")
			if rows[0]["path"] != wantPath {
				t.Errorf("path = %v, want %q", rows[0]["path"], wantPath)
			}
			agents, ok := rows[0]["agents"].([]any)
			if !ok || len(agents) != 1 || agents[0] != tt.agent {
				t.Errorf("agents = %#v, want %s", rows[0]["agents"], tt.agent)
			}
		})
	}
}

func TestListGlobalOpenClawDiscovery(t *testing.T) {
	tests := []struct {
		name         string
		existingDirs []string
		installDir   string
	}{
		{name: "OpenClaw wins existing priority", existingDirs: []string{".clawdbot", ".openclaw"}, installDir: ".openclaw"},
		{name: "Clawdbot existing choice", existingDirs: []string{".clawdbot"}, installDir: ".clawdbot"},
		{name: "Moltbot existing choice", existingDirs: []string{".moltbot"}, installDir: ".moltbot"},
		{name: "OpenClaw default", installDir: ".openclaw"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			isolateListGlobalEnvironment(t, home)
			for _, dir := range tt.existingDirs {
				if err := os.MkdirAll(filepath.Join(home, dir), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			writeInventorySkill(t, filepath.Join(home, tt.installDir, "skills"), "openclaw-skill")
			chdir(t, t.TempDir())

			var out, errOut bytes.Buffer
			if code := Main([]string{"list", "--global", "--json"}, &out, &errOut); code != ExitOK {
				t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
			}
			var rows []map[string]any
			if err := json.Unmarshal(out.Bytes(), &rows); err != nil {
				t.Fatal(err)
			}
			if len(rows) != 1 || rows[0]["name"] != "openclaw-skill" {
				t.Fatalf("rows = %s, want OpenClaw discovery", out.String())
			}
			wantPath := filepath.Join(home, tt.installDir, "skills", "openclaw-skill")
			if rows[0]["path"] != wantPath {
				t.Errorf("path = %v, want %q", rows[0]["path"], wantPath)
			}
		})
	}
}

func TestListGlobalUniversalFilter(t *testing.T) {
	home := t.TempDir()
	isolateListGlobalEnvironment(t, home)
	writeInventorySkill(t, filepath.Join(home, ".agents", "skills"), "universal-tracked")
	writeInventorySkill(t, filepath.Join(home, ".agents", "skills"), "universal-untracked")
	writeInventorySkill(t, filepath.Join(home, ".claude", "skills"), "claude-excluded")
	lockPath := filepath.Join(home, "xdg-state", "unpx", ".unpx-lock.json")
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		t.Fatal(err)
	}
	lockBody := `{"version":1,"skills":{"universal-tracked":{"source":"acme/universal","sourceType":"github"}}}`
	if err := os.WriteFile(lockPath, []byte(lockBody), 0o644); err != nil {
		t.Fatal(err)
	}
	chdir(t, t.TempDir())

	var out, errOut bytes.Buffer
	if code := Main([]string{"list", "--global", "--agent", "universal", "--json"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	var rows []map[string]any
	if err := json.Unmarshal(out.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0]["name"] != "universal-tracked" || rows[1]["name"] != "universal-untracked" {
		t.Errorf("rows = %s, want canonical tracked and untracked Universal skills", out.String())
	}
}

func TestListGlobalEnvironmentIsolation(t *testing.T) {
	home := t.TempDir()
	inheritedConfig := t.TempDir()
	inheritedClaude := t.TempDir()
	inheritedHermes := t.TempDir()
	writeInventorySkill(t, filepath.Join(inheritedConfig, "agents", "skills"), "inherited-universal")
	writeInventorySkill(t, filepath.Join(inheritedClaude, "skills"), "inherited-claude")
	writeInventorySkill(t, filepath.Join(inheritedHermes, "skills"), "inherited-hermes")
	t.Setenv("XDG_CONFIG_HOME", inheritedConfig)
	t.Setenv("CLAUDE_CONFIG_DIR", inheritedClaude)
	t.Setenv("HERMES_HOME", inheritedHermes)
	isolateListGlobalEnvironment(t, home)
	chdir(t, t.TempDir())

	var out, errOut bytes.Buffer
	if code := Main([]string{"list", "--global", "--json"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	if out.String() != "[]\n" {
		t.Errorf("inherited global paths were scanned: %s", out.String())
	}
}

func TestListAgentDirectoryDiscovery(t *testing.T) {
	root := t.TempDir()
	writeInventorySkill(t, filepath.Join(root, ".claude", "skills"), "manual-skill")
	chdir(t, root)

	var out, errOut bytes.Buffer
	if code := Main([]string{"list", "--json"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	var rows []map[string]any
	if err := json.Unmarshal(out.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0]["name"] != "manual-skill" || rows[0]["managedBy"] != nil {
		t.Fatalf("rows = %s, want one untracked agent-specific skill", out.String())
	}
	workingDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	wantPath := filepath.Join(workingDir, ".claude", "skills", "manual-skill")
	if rows[0]["path"] != wantPath {
		t.Errorf("path = %v, want %q", rows[0]["path"], wantPath)
	}
	agents, ok := rows[0]["agents"].([]any)
	if !ok || len(agents) != 1 || agents[0] != "claude-code" {
		t.Errorf("agents = %#v, want claude-code", rows[0]["agents"])
	}
}

func TestListAgentDeduplication(t *testing.T) {
	tests := []struct {
		name          string
		canonical     bool
		wantPathParts []string
	}{
		{
			name:          "canonical path wins",
			canonical:     true,
			wantPathParts: []string{".agents", "skills", "shared-skill"},
		},
		{
			name:          "deterministic agent path fallback",
			wantPathParts: []string{".adal", "skills", "shared-skill"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			if tt.canonical {
				writeInventorySkill(t, filepath.Join(root, ".agents", "skills"), "shared-skill")
			}
			for _, dir := range []string{".claude", ".adal"} {
				writeInventorySkill(t, filepath.Join(root, dir, "skills"), "shared-skill")
			}
			chdir(t, root)

			var out, errOut bytes.Buffer
			if code := Main([]string{"list", "--json"}, &out, &errOut); code != ExitOK {
				t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
			}
			var rows []map[string]any
			if err := json.Unmarshal(out.Bytes(), &rows); err != nil {
				t.Fatal(err)
			}
			if len(rows) != 1 {
				t.Fatalf("rows = %s, want one deduplicated skill", out.String())
			}
			workingDir, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			wantPath := filepath.Join(append([]string{workingDir}, tt.wantPathParts...)...)
			if rows[0]["path"] != wantPath {
				t.Errorf("path = %v, want %q", rows[0]["path"], wantPath)
			}
			agents, ok := rows[0]["agents"].([]any)
			if !ok || len(agents) != 2 || agents[0] != "adal" || agents[1] != "claude-code" {
				t.Errorf("agents = %#v, want adal and claude-code", rows[0]["agents"])
			}
		})
	}
}

func TestListAgentSymlinkDeduplication(t *testing.T) {
	root := t.TempDir()
	canonical := filepath.Join(root, ".agents", "skills")
	writeInventorySkill(t, canonical, "linked-skill")
	agentRoot := filepath.Join(root, ".claude", "skills")
	if err := os.MkdirAll(agentRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(canonical, "linked-skill")
	link := filepath.Join(agentRoot, "linked-skill")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("directory symlinks unavailable: %v", err)
	}
	chdir(t, root)

	var out, errOut bytes.Buffer
	if code := Main([]string{"list", "--json"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	var rows []map[string]any
	if err := json.Unmarshal(out.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	workingDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	wantPath := filepath.Join(workingDir, ".agents", "skills", "linked-skill")
	if len(rows) != 1 || rows[0]["path"] != wantPath {
		t.Fatalf("rows = %s, want canonical symlink deduplication", out.String())
	}
	agents, ok := rows[0]["agents"].([]any)
	if !ok || len(agents) != 1 || agents[0] != "claude-code" {
		t.Errorf("agents = %#v, want claude-code", rows[0]["agents"])
	}
}

func TestListAgentFilteringMultipleCopies(t *testing.T) {
	for _, global := range []bool{false, true} {
		name := "project"
		if global {
			name = "global"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			cwd := root
			lockPath := filepath.Join(root, "unpx-lock.json")
			if global {
				isolateListGlobalEnvironment(t, root)
				cwd = t.TempDir()
				lockPath = filepath.Join(root, "xdg-state", "unpx", ".unpx-lock.json")
			}
			for _, agentDir := range []string{".adal", ".claude"} {
				writeInventorySkill(t, filepath.Join(root, agentDir, "skills"), "shared-tracked")
				writeInventorySkill(t, filepath.Join(root, agentDir, "skills"), "shared-untracked")
			}
			if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
				t.Fatal(err)
			}
			lockBody := `{"version":1,"skills":{"shared-tracked":{"source":"acme/shared","sourceType":"github","agents":["adal","claude-code"]}}}`
			if err := os.WriteFile(lockPath, []byte(lockBody), 0o644); err != nil {
				t.Fatal(err)
			}
			chdir(t, cwd)
			resolvedRoot := root
			if !global {
				var err error
				resolvedRoot, err = os.Getwd()
				if err != nil {
					t.Fatal(err)
				}
			}

			args := []string{"list", "--agent", "claude-code", "--json"}
			if global {
				args = append(args, "--global")
			}
			var out, errOut bytes.Buffer
			if code := Main(args, &out, &errOut); code != ExitOK {
				t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
			}
			var rows []map[string]any
			if err := json.Unmarshal(out.Bytes(), &rows); err != nil {
				t.Fatal(err)
			}
			if len(rows) != 2 || rows[0]["name"] != "shared-tracked" || rows[1]["name"] != "shared-untracked" {
				t.Fatalf("rows = %s, want tracked and untracked Claude copies", out.String())
			}
			for _, row := range rows {
				wantPath := filepath.Join(resolvedRoot, ".claude", "skills", row["name"].(string))
				if row["path"] != wantPath {
					t.Errorf("%s path = %v, want %q", row["name"], row["path"], wantPath)
				}
				agents, ok := row["agents"].([]any)
				if !ok || len(agents) != 1 || agents[0] != "claude-code" {
					t.Errorf("%s agents = %#v, want only claude-code", row["name"], row["agents"])
				}
			}
		})
	}
}

func setupListFilterFixture(t *testing.T, global bool) {
	t.Helper()
	root := t.TempDir()
	cwd := root
	unpxPath := filepath.Join(root, "unpx-lock.json")
	npxPath := filepath.Join(root, "skills-lock.json")
	npxVersion := 2
	if global {
		isolateListGlobalEnvironment(t, root)
		state := filepath.Join(root, "xdg-state")
		cwd = t.TempDir()
		unpxPath = filepath.Join(state, "unpx", ".unpx-lock.json")
		npxPath = filepath.Join(state, "skills", ".skill-lock.json")
		npxVersion = 3
	}
	writeInventorySkill(t, filepath.Join(root, ".agents", "skills"), "canonical-skill")
	writeInventorySkill(t, filepath.Join(root, ".claude", "skills"), "claude-tracked")
	writeInventorySkill(t, filepath.Join(root, ".claude", "skills"), "claude-npx-tracked")
	writeInventorySkill(t, filepath.Join(root, ".claude", "skills"), "claude-untracked")
	writeInventorySkill(t, filepath.Join(root, ".adal", "skills"), "adal-untracked")
	unpxLock := `{"version":1,"skills":{
		"canonical-skill":{"source":"acme/canonical","sourceType":"github","agents":["codex"]},
		"claude-tracked":{"source":"acme/claude","sourceType":"github","agents":["claude-code"]},
		"missing-skill":{"source":"acme/missing","sourceType":"github","agents":["claude-code"]}
	}}`
	npxLock := fmt.Sprintf(`{"version":%d,"skills":{
		"claude-npx-tracked":{"source":"acme/claude-npx","sourceType":"github"},
		"missing-npx":{"source":"acme/missing-npx","sourceType":"github"}
	}}`, npxVersion)
	for path, content := range map[string]string{unpxPath: unpxLock, npxPath: npxLock} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	chdir(t, cwd)
}

func TestListAgentFiltering(t *testing.T) {
	tests := []struct {
		name      string
		global    bool
		agent     string
		wantNames []string
	}{
		{name: "project Claude tracked and untracked", agent: "claude-code", wantNames: []string{"claude-tracked", "claude-npx-tracked", "claude-untracked"}},
		{name: "project canonical agent", agent: "codex", wantNames: []string{"canonical-skill"}},
		{name: "global Claude tracked and untracked", global: true, agent: "claude-code", wantNames: []string{"claude-tracked", "claude-npx-tracked", "claude-untracked"}},
		{name: "global canonical agent", global: true, agent: "codex", wantNames: []string{"canonical-skill"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupListFilterFixture(t, tt.global)
			args := []string{"list", "--json", "--agent", tt.agent}
			if tt.global {
				args = append(args, "--global")
			}
			var out, errOut bytes.Buffer
			if code := Main(args, &out, &errOut); code != ExitOK {
				t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
			}
			var rows []map[string]any
			if err := json.Unmarshal(out.Bytes(), &rows); err != nil {
				t.Fatal(err)
			}
			if len(rows) != len(tt.wantNames) {
				t.Fatalf("rows = %s, want %v", out.String(), tt.wantNames)
			}
			for i, want := range tt.wantNames {
				if rows[i]["name"] != want {
					t.Errorf("row %d name = %v, want %q", i, rows[i]["name"], want)
				}
				if rows[i]["status"] == "missing" {
					t.Errorf("missing row survived agent filter: %+v", rows[i])
				}
			}

			if tt.agent == "claude-code" {
				out.Reset()
				args = []string{"list", "--agent", tt.agent}
				if tt.global {
					args = append(args, "--global")
				}
				if code := Main(args, &out, &errOut); code != ExitOK {
					t.Fatalf("text exit = %d, stderr = %q", code, errOut.String())
				}
				text := out.String()
				if strings.Contains(text, "Missing:") || strings.Contains(text, "adal-untracked") || strings.Contains(text, "canonical-skill") {
					t.Errorf("text filter mismatch:\n%s", text)
				}
			}
		})
	}
}

func TestListGlobalAgentDiscovery(t *testing.T) {
	tests := []struct {
		name      string
		canonical bool
	}{
		{name: "agent-specific path"},
		{name: "canonical path preferred", canonical: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			isolateListGlobalEnvironment(t, home)
			writeInventorySkill(t, filepath.Join(home, ".claude", "skills"), "global-skill")
			if tt.canonical {
				writeInventorySkill(t, filepath.Join(home, ".agents", "skills"), "global-skill")
			}
			chdir(t, t.TempDir())

			var out, errOut bytes.Buffer
			if code := Main([]string{"list", "--global", "--json"}, &out, &errOut); code != ExitOK {
				t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
			}
			var rows []map[string]any
			if err := json.Unmarshal(out.Bytes(), &rows); err != nil {
				t.Fatal(err)
			}
			if len(rows) != 1 || rows[0]["name"] != "global-skill" {
				t.Fatalf("rows = %s, want one global skill", out.String())
			}
			wantDir := ".claude"
			if tt.canonical {
				wantDir = ".agents"
			}
			wantPath := filepath.Join(home, wantDir, "skills", "global-skill")
			if rows[0]["path"] != wantPath {
				t.Errorf("path = %v, want %q", rows[0]["path"], wantPath)
			}
			agents, ok := rows[0]["agents"].([]any)
			if !ok || len(agents) != 1 || agents[0] != "claude-code" {
				t.Errorf("agents = %#v, want claude-code", rows[0]["agents"])
			}
		})
	}
}
