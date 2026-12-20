package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func writeInventorySkill(t *testing.T, root, name string) {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := fmt.Sprintf("---\nname: %s\ndescription: Test skill %s\n---\n", name, name)
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

const mixedUnpxLock = `{"version":1,"skills":{
	"unpx-only":{"source":"acme/unpx","sourceUrl":"https://github.com/acme/unpx","sourceType":"github","ref":"main","skillName":"original-unpx","agents":["claude-code"]},
	"shared-skill":{"source":"acme/shared","sourceType":"github","agents":["codex"]},
	"missing-unpx":{"source":"acme/missing-unpx","sourceType":"github"},
	"shared-missing":{"source":"acme/shared-missing","sourceType":"github"}
}}`

const mixedNpxSkills = `{
	"npx-only":{"source":"acme/npx","sourceType":"github"},
	"shared-skill":{"source":"acme/shared-npx","sourceType":"github"},
	"missing-npx":{"source":"acme/missing-npx","sourceType":"github"},
	"shared-missing":{"source":"acme/shared-missing-npx","sourceType":"github"}
}`

func setupMixedInventory(t *testing.T, global bool) {
	t.Helper()
	root := t.TempDir()
	cwd := root
	store := filepath.Join(root, ".agents", "skills")
	unpxPath := filepath.Join(root, "unpx-lock.json")
	npxPath := filepath.Join(root, "skills-lock.json")
	npxVersion := 2
	if global {
		t.Setenv("HOME", root)
		t.Setenv("USERPROFILE", root)
		state := filepath.Join(root, "xdg")
		t.Setenv("XDG_STATE_HOME", state)
		cwd = t.TempDir()
		unpxPath = filepath.Join(state, "unpx", ".unpx-lock.json")
		npxPath = filepath.Join(state, "skills", ".skill-lock.json")
		npxVersion = 3
	}
	for _, name := range []string{"unpx-only", "npx-only", "shared-skill", "ponytail"} {
		writeInventorySkill(t, store, name)
	}
	if err := os.MkdirAll(filepath.Join(store, "not-a-skill"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(store, "invalid-skill"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store, "invalid-skill", "SKILL.md"), []byte("not frontmatter"), 0o644); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		unpxPath: mixedUnpxLock,
		npxPath:  fmt.Sprintf(`{"version":%d,"skills":%s}`, npxVersion, mixedNpxSkills),
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(cwd); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWD) })
}

func mixedInventoryText(prefix string) string {
	path := func(name string) string {
		return prefix + string(os.PathSeparator) + filepath.Join(".agents", "skills", name)
	}
	return "Tracked: in the lock file, on disk\n" +
		"  unpx\n" +
		fmt.Sprintf("    shared-skill  %s\n", path("shared-skill")) +
		fmt.Sprintf("    unpx-only     %s\n", path("unpx-only")) +
		"  npx\n" +
		fmt.Sprintf("    npx-only      %s\n", path("npx-only")) +
		fmt.Sprintf("    shared-skill  %s\n", path("shared-skill")) +
		"\nMissing: in the lock file, not on disk\n" +
		"  unpx\n" +
		"    missing-unpx    Source: acme/missing-unpx\n" +
		"    shared-missing  Source: acme/shared-missing\n" +
		"  npx\n" +
		"    missing-npx     Source: acme/missing-npx\n" +
		"    shared-missing  Source: acme/shared-missing-npx\n" +
		"\nUntracked: not in a lock file, on disk\n" +
		fmt.Sprintf("  ponytail  %s\n", path("ponytail"))
}

func TestListCanonicalInventoryText(t *testing.T) {
	tests := []struct {
		name   string
		global bool
		prefix string
	}{
		{name: "project", prefix: "."},
		{name: "global", global: true, prefix: "~"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupMixedInventory(t, tt.global)
			args := []string{"list"}
			if tt.global {
				args = append(args, "--global")
			}
			var out, errOut bytes.Buffer
			if code := Main(args, &out, &errOut); code != ExitOK {
				t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
			}
			if want := mixedInventoryText(tt.prefix); out.String() != want {
				t.Errorf("output mismatch\n--- got ---\n%s\n--- want ---\n%s", out.String(), want)
			}
		})
	}
}

func TestListCanonicalInventoryJSON(t *testing.T) {
	tests := []struct {
		name   string
		global bool
	}{
		{name: "project"},
		{name: "global", global: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupMixedInventory(t, tt.global)
			args := []string{"list", "--json"}
			if tt.global {
				args = append(args, "--global")
			}
			var out, errOut bytes.Buffer
			if code := Main(args, &out, &errOut); code != ExitOK {
				t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
			}
			var rows []map[string]any
			if err := json.Unmarshal(out.Bytes(), &rows); err != nil {
				t.Fatalf("json parse: %v\n%s", err, out.String())
			}
			wantRelationships := [][2]string{
				{"shared-skill", "unpx"},
				{"unpx-only", "unpx"},
				{"npx-only", "npx skills"},
				{"shared-skill", "npx skills"},
				{"missing-unpx", "unpx"},
				{"shared-missing", "unpx"},
				{"missing-npx", "npx skills"},
				{"shared-missing", "npx skills"},
				{"ponytail", ""},
			}
			if len(rows) != len(wantRelationships) {
				t.Fatalf("row count = %d, want %d: %s", len(rows), len(wantRelationships), out.String())
			}
			for i, want := range wantRelationships {
				if rows[i]["name"] != want[0] {
					t.Errorf("row %d name = %v, want %q", i, rows[i]["name"], want[0])
				}
				managedBy := rows[i]["managedBy"]
				if want[1] == "" {
					if managedBy != nil {
						t.Errorf("untracked managedBy = %v, want null", managedBy)
					}
				} else if managedBy != want[1] {
					t.Errorf("row %d managedBy = %v, want %q", i, managedBy, want[1])
				}
				if rows[i]["scope"] != tt.name {
					t.Errorf("row %d scope = %v, want %q", i, rows[i]["scope"], tt.name)
				}
			}

			unpxOnly := rows[1]
			if unpxOnly["source"] != "acme/unpx" || unpxOnly["sourceUrl"] != "https://github.com/acme/unpx" ||
				unpxOnly["sourceType"] != "github" || unpxOnly["renamedFrom"] != "original-unpx" {
				t.Errorf("unpx lock metadata not retained: %+v", unpxOnly)
			}
			for i, row := range rows {
				if i == 1 || i == 8 {
					continue
				}
				for _, field := range []string{"sourceUrl", "renamedFrom"} {
					if value, present := row[field]; present {
						t.Errorf("tracked/missing row %d %s = %#v, want omitted", i, field, value)
					}
				}
			}
			agents, ok := unpxOnly["agents"].([]any)
			if !ok || len(agents) != 1 || agents[0] != "claude-code" {
				t.Errorf("unpx agents = %#v, want claude-code", unpxOnly["agents"])
			}
			if _, present := unpxOnly["status"]; present {
				t.Errorf("installed row contains status: %+v", unpxOnly)
			}
			for _, i := range []int{4, 5, 6, 7} {
				if rows[i]["path"] != nil || rows[i]["status"] != "missing" {
					t.Errorf("missing row %d = %+v", i, rows[i])
				}
			}
			untracked := rows[8]
			for _, field := range []string{"source", "sourceUrl", "sourceType", "renamedFrom"} {
				value, present := untracked[field]
				if !present || value != nil {
					t.Errorf("untracked %s = %#v (present %v), want null", field, value, present)
				}
			}
			if untracked["path"] == nil {
				t.Error("untracked installed path is null")
			}
		})
	}
}

func TestListRenamedInstallCorrelation(t *testing.T) {
	tests := []struct {
		name      string
		lockName  string
		lockBody  string
		managedBy string
	}{
		{
			name:      "unpx",
			lockName:  "unpx-lock.json",
			lockBody:  `{"version":1,"skills":{"renamed-install":{"source":"acme/renamed","sourceType":"github","skillName":"original-skill"}}}`,
			managedBy: "unpx",
		},
		{
			name:      "npx",
			lockName:  "skills-lock.json",
			lockBody:  `{"version":2,"skills":{"renamed-install":{"source":"acme/renamed","sourceType":"github","skillName":"original-skill"}}}`,
			managedBy: "npx skills",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			store := filepath.Join(root, ".agents", "skills", "renamed-install")
			if err := os.MkdirAll(store, 0o755); err != nil {
				t.Fatal(err)
			}
			content := "---\nname: original-skill\ndescription: Renamed installation\n---\n"
			if err := os.WriteFile(filepath.Join(store, "SKILL.md"), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, tt.lockName), []byte(tt.lockBody), 0o644); err != nil {
				t.Fatal(err)
			}
			oldWD, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chdir(root); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chdir(oldWD) })

			var out, errOut bytes.Buffer
			if code := Main([]string{"list", "--json"}, &out, &errOut); code != ExitOK {
				t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
			}
			var rows []map[string]any
			if err := json.Unmarshal(out.Bytes(), &rows); err != nil {
				t.Fatal(err)
			}
			if len(rows) != 1 {
				t.Fatalf("rows = %s, want one tracked relationship", out.String())
			}
			row := rows[0]
			if row["name"] != "original-skill" || row["managedBy"] != tt.managedBy {
				t.Errorf("row = %+v", row)
			}
			if row["status"] != nil || row["path"] == nil {
				t.Errorf("renamed install became missing or untracked: %+v", row)
			}
		})
	}
}

func TestListDefinitionCompatibility(t *testing.T) {
	tests := []struct {
		name     string
		files    map[string]string
		wantName string
	}{
		{
			name:     "BOM before frontmatter",
			files:    map[string]string{"SKILL.md": "\ufeff---\nname: bom-skill\ndescription: Valid\n---\n"},
			wantName: "bom-skill",
		},
		{
			name:     "leading blank lines",
			files:    map[string]string{"SKILL.md": "\n\n---\nname: blank-skill\ndescription: Valid\n---\n"},
			wantName: "blank-skill",
		},
		{
			name:     "HTML comment before frontmatter",
			files:    map[string]string{"SKILL.md": "<!-- license -->\n---\nname: comment-skill\ndescription: Valid\n---\n"},
			wantName: "comment-skill",
		},
		{
			name:     "lowercase skill filename",
			files:    map[string]string{"skill.md": "---\nname: lowercase-skill\ndescription: Valid\n---\n"},
			wantName: "lowercase-skill",
		},
		{
			name:     "quoted numeric name is a string",
			files:    map[string]string{"SKILL.md": "---\nname: \"123\"\ndescription: Valid\n---\n"},
			wantName: "123",
		},
		{
			name:     "quoted scalars with inline comments",
			files:    map[string]string{"SKILL.md": "---\nname: \"quoted-skill\" # comment\ndescription: 'Valid' # comment\n---\n"},
			wantName: "quoted-skill",
		},
		{
			name:     "folded description is a string",
			files:    map[string]string{"SKILL.md": "---\nname: folded-skill\ndescription: >\n  Valid description\n---\n"},
			wantName: "folded-skill",
		},
		{
			name:  "numeric name rejected",
			files: map[string]string{"SKILL.md": "---\nname: 123\ndescription: Valid\n---\n"},
		},
		{
			name:  "boolean description rejected",
			files: map[string]string{"SKILL.md": "---\nname: bool-skill\ndescription: false\n---\n"},
		},
		{
			name:  "collection name rejected",
			files: map[string]string{"SKILL.md": "---\nname: [one, two]\ndescription: Valid\n---\n"},
		},
		{
			name:  "mapping description rejected",
			files: map[string]string{"SKILL.md": "---\nname: mapping-skill\ndescription:\n  nested: value\n---\n"},
		},
		{
			name:  "malformed unrelated YAML rejected",
			files: map[string]string{"SKILL.md": "---\nname: valid-skill\ndescription: Valid\nbroken: [\n---\n"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			store := filepath.Join(root, ".agents", "skills", "candidate")
			if err := os.MkdirAll(store, 0o755); err != nil {
				t.Fatal(err)
			}
			for name, content := range tt.files {
				if err := os.WriteFile(filepath.Join(store, name), []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			oldWD, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chdir(root); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chdir(oldWD) })

			var out, errOut bytes.Buffer
			if code := Main([]string{"list", "--json"}, &out, &errOut); code != ExitOK {
				t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
			}
			var rows []map[string]any
			if err := json.Unmarshal(out.Bytes(), &rows); err != nil {
				t.Fatal(err)
			}
			if tt.wantName == "" {
				if len(rows) != 0 {
					t.Errorf("rows = %s, want invalid skill ignored", out.String())
				}
				return
			}
			if len(rows) != 1 || rows[0]["name"] != tt.wantName {
				t.Errorf("rows = %s, want %q", out.String(), tt.wantName)
			}
		})
	}
}

func TestListNonASCIIIdentities(t *testing.T) {
	tests := []struct {
		name   string
		global bool
	}{
		{name: "project"},
		{name: "global", global: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			cwd := root
			if tt.global {
				t.Setenv("HOME", root)
				t.Setenv("USERPROFILE", root)
				t.Setenv("XDG_STATE_HOME", filepath.Join(root, "xdg"))
				cwd = t.TempDir()
			}
			store := filepath.Join(root, ".agents", "skills")
			for _, name := range []string{"代码审查", "レビュー"} {
				writeInventorySkill(t, store, name)
			}
			oldWD, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chdir(cwd); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chdir(oldWD) })

			args := []string{"list", "--json"}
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
			if len(rows) != 2 {
				t.Fatalf("rows = %s, want both non-ASCII skills", out.String())
			}
			got := map[string]bool{rows[0]["name"].(string): true, rows[1]["name"].(string): true}
			if !got["代码审查"] || !got["レビュー"] {
				t.Errorf("rows = %+v", rows)
			}
		})
	}
}

func TestListNFCLockCorrelation(t *testing.T) {
	root := t.TempDir()
	store := filepath.Join(root, ".agents", "skills", "accented")
	if err := os.MkdirAll(store, 0o755); err != nil {
		t.Fatal(err)
	}
	content := "---\nname: café\ndescription: NFC skill\n---\n"
	if err := os.WriteFile(filepath.Join(store, "SKILL.md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	lockBody := "{\"version\":1,\"skills\":{\"cafe\\u0301\":{\"source\":\"acme/nfc\",\"sourceType\":\"github\"}}}"
	if err := os.WriteFile(filepath.Join(root, "unpx-lock.json"), []byte(lockBody), 0o644); err != nil {
		t.Fatal(err)
	}
	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWD) })

	var out, errOut bytes.Buffer
	if code := Main([]string{"list", "--json"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	var rows []map[string]any
	if err := json.Unmarshal(out.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0]["name"] != "café" || rows[0]["managedBy"] != "unpx" {
		t.Errorf("rows = %s, want one NFC/NFD tracked relationship", out.String())
	}
}

func TestListCaseTieOrderingDeterministic(t *testing.T) {
	root := t.TempDir()
	lockBody := `{"version":1,"skills":{"foo":{"source":"acme/foo","sourceType":"github"},"Foo":{"source":"acme/Foo","sourceType":"github"}}}`
	if err := os.WriteFile(filepath.Join(root, "unpx-lock.json"), []byte(lockBody), 0o644); err != nil {
		t.Fatal(err)
	}
	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWD) })

	wantText := "Missing: in the lock file, not on disk\n" +
		"  unpx\n" +
		"    Foo  Source: acme/Foo\n" +
		"    foo  Source: acme/foo\n"
	var firstJSON string
	for range 25 {
		var textOut, textErr bytes.Buffer
		if code := Main([]string{"list"}, &textOut, &textErr); code != ExitOK {
			t.Fatalf("text exit = %d, stderr = %q", code, textErr.String())
		}
		if textOut.String() != wantText {
			t.Fatalf("text order mismatch\n--- got ---\n%s\n--- want ---\n%s", textOut.String(), wantText)
		}

		var jsonOut, jsonErr bytes.Buffer
		if code := Main([]string{"list", "--json"}, &jsonOut, &jsonErr); code != ExitOK {
			t.Fatalf("json exit = %d, stderr = %q", code, jsonErr.String())
		}
		if firstJSON == "" {
			firstJSON = jsonOut.String()
		} else if jsonOut.String() != firstJSON {
			t.Fatalf("JSON order changed between invocations\n--- first ---\n%s\n--- next ---\n%s", firstJSON, jsonOut.String())
		}
		var rows []map[string]any
		if err := json.Unmarshal(jsonOut.Bytes(), &rows); err != nil {
			t.Fatal(err)
		}
		if len(rows) != 2 || rows[0]["name"] != "Foo" || rows[1]["name"] != "foo" {
			t.Fatalf("JSON rows = %s", jsonOut.String())
		}
	}
}

func TestListLeadingSeparatorCorrelation(t *testing.T) {
	tests := []struct {
		name   string
		global bool
	}{
		{name: "project"},
		{name: "global", global: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			cwd := root
			lockPath := filepath.Join(root, "unpx-lock.json")
			if tt.global {
				t.Setenv("HOME", root)
				t.Setenv("USERPROFILE", root)
				state := filepath.Join(root, "xdg")
				t.Setenv("XDG_STATE_HOME", state)
				cwd = t.TempDir()
				lockPath = filepath.Join(state, "unpx", ".unpx-lock.json")
			}
			store := filepath.Join(root, ".agents", "skills", "separator")
			if err := os.MkdirAll(store, 0o755); err != nil {
				t.Fatal(err)
			}
			content := "---\nname: -コード\ndescription: Leading separator\n---\n"
			if err := os.WriteFile(filepath.Join(store, "SKILL.md"), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			lockBody := `{"version":1,"skills":{"コード":{"source":"acme/unicode","sourceType":"github"}}}`
			if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(lockPath, []byte(lockBody), 0o644); err != nil {
				t.Fatal(err)
			}
			oldWD, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chdir(cwd); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chdir(oldWD) })

			args := []string{"list", "--json"}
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
			if len(rows) != 1 || rows[0]["name"] != "-コード" || rows[0]["managedBy"] != "unpx" {
				t.Errorf("rows = %s, want one tracked relationship", out.String())
			}
		})
	}
}

func TestListMetadataSanitization(t *testing.T) {
	tests := []struct {
		name     string
		yamlName string
		lockKey  string
		wantName string
	}{
		{
			name:     "YAML escaped newline",
			yamlName: `"line1\nline2"`,
			lockKey:  "line1 line2",
			wantName: "line1 line2",
		},
		{
			name:     "ANSI escape sequences",
			yamlName: `"safe\e[31m-red\e[0m"`,
			lockKey:  "safe-red",
			wantName: "safe-red",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			store := filepath.Join(root, ".agents", "skills", "candidate")
			if err := os.MkdirAll(store, 0o755); err != nil {
				t.Fatal(err)
			}
			content := fmt.Sprintf("---\nname: %s\ndescription: Valid\n---\n", tt.yamlName)
			if err := os.WriteFile(filepath.Join(store, "SKILL.md"), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			lockBody := fmt.Sprintf(`{"version":1,"skills":{%q:{"source":"acme/metadata","sourceType":"github"}}}`, tt.lockKey)
			if err := os.WriteFile(filepath.Join(root, "unpx-lock.json"), []byte(lockBody), 0o644); err != nil {
				t.Fatal(err)
			}
			oldWD, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chdir(root); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chdir(oldWD) })

			var textOut, textErr bytes.Buffer
			if code := Main([]string{"list"}, &textOut, &textErr); code != ExitOK {
				t.Fatalf("text exit = %d, stderr = %q", code, textErr.String())
			}
			wantPath := "." + string(os.PathSeparator) + filepath.Join(".agents", "skills", "candidate")
			wantText := "Tracked: in the lock file, on disk\n" +
				"  unpx\n" +
				fmt.Sprintf("    %s  %s\n", tt.wantName, wantPath)
			if textOut.String() != wantText {
				t.Errorf("unsafe or multiline text\n--- got ---\n%q\n--- want ---\n%q", textOut.String(), wantText)
			}

			var jsonOut, jsonErr bytes.Buffer
			if code := Main([]string{"list", "--json"}, &jsonOut, &jsonErr); code != ExitOK {
				t.Fatalf("json exit = %d, stderr = %q", code, jsonErr.String())
			}
			var rows []map[string]any
			if err := json.Unmarshal(jsonOut.Bytes(), &rows); err != nil {
				t.Fatal(err)
			}
			if len(rows) != 1 || rows[0]["name"] != tt.wantName || rows[0]["managedBy"] != "unpx" {
				t.Errorf("rows = %s, want sanitized tracked name %q", jsonOut.String(), tt.wantName)
			}
		})
	}
}

func TestListJSONEmptyTrackerMetadata(t *testing.T) {
	root := t.TempDir()
	store := filepath.Join(root, ".agents", "skills")
	for _, name := range []string{"tracked-empty", "untracked"} {
		writeInventorySkill(t, store, name)
	}
	lockBody := `{"version":1,"skills":{
		"tracked-empty":{"source":"","sourceType":""},
		"missing-empty":{"source":"","sourceType":""}
	}}`
	if err := os.WriteFile(filepath.Join(root, "unpx-lock.json"), []byte(lockBody), 0o644); err != nil {
		t.Fatal(err)
	}
	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWD) })

	var out, errOut bytes.Buffer
	if code := Main([]string{"list", "--json"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	var rows []map[string]any
	if err := json.Unmarshal(out.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %s, want tracked, missing, and untracked", out.String())
	}
	for i := range 2 {
		for _, field := range []string{"source", "sourceType"} {
			value, present := rows[i][field]
			if !present || value != "" {
				t.Errorf("row %d %s = %#v (present %v), want empty string", i, field, value, present)
			}
		}
		for _, field := range []string{"sourceUrl", "renamedFrom"} {
			if value, present := rows[i][field]; present {
				t.Errorf("row %d %s = %#v, want omitted", i, field, value)
			}
		}
	}
	for _, field := range []string{"source", "sourceUrl", "sourceType", "renamedFrom", "managedBy"} {
		value, present := rows[2][field]
		if !present || value != nil {
			t.Errorf("untracked %s = %#v (present %v), want explicit null", field, value, present)
		}
	}
}
