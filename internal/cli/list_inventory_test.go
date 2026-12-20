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

func setupProjectInventory(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	store := filepath.Join(root, ".agents", "skills")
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

	unpxLock := `{"version":1,"skills":{
		"unpx-only":{"source":"acme/unpx","sourceUrl":"https://github.com/acme/unpx","sourceType":"github","ref":"main","skillName":"original-unpx","agents":["claude-code"]},
		"shared-skill":{"source":"acme/shared","sourceType":"github","agents":["codex"]},
		"missing-unpx":{"source":"acme/missing-unpx","sourceType":"github"},
		"shared-missing":{"source":"acme/shared-missing","sourceType":"github"}
	}}`
	if err := os.WriteFile(filepath.Join(root, "unpx-lock.json"), []byte(unpxLock), 0o644); err != nil {
		t.Fatal(err)
	}
	npxLock := `{"version":2,"skills":{
		"npx-only":{"source":"acme/npx","sourceType":"github"},
		"shared-skill":{"source":"acme/shared-npx","sourceType":"github"},
		"missing-npx":{"source":"acme/missing-npx","sourceType":"github"},
		"shared-missing":{"source":"acme/shared-missing-npx","sourceType":"github"}
	}}`
	if err := os.WriteFile(filepath.Join(root, "skills-lock.json"), []byte(npxLock), 0o644); err != nil {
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
	return root
}

func TestListCanonicalInventoryProjectText(t *testing.T) {
	setupProjectInventory(t)
	var out, errOut bytes.Buffer
	if code := Main([]string{"list"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}

	path := func(name string) string {
		return "." + string(os.PathSeparator) + filepath.Join(".agents", "skills", name)
	}
	want := "Tracked: in the lock file, on disk\n" +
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
	if got := out.String(); got != want {
		t.Errorf("output mismatch\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

func TestListCanonicalInventoryProjectJSON(t *testing.T) {
	setupProjectInventory(t)
	var out, errOut bytes.Buffer
	if code := Main([]string{"list", "--json"}, &out, &errOut); code != ExitOK {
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
	}

	unpxOnly := rows[1]
	if unpxOnly["source"] != "acme/unpx" || unpxOnly["sourceUrl"] != "https://github.com/acme/unpx" ||
		unpxOnly["sourceType"] != "github" || unpxOnly["renamedFrom"] != "original-unpx" {
		t.Errorf("unpx lock metadata not retained: %+v", unpxOnly)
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
}

func setupGlobalInventory(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	state := filepath.Join(home, "xdg")
	t.Setenv("XDG_STATE_HOME", state)

	store := filepath.Join(home, ".agents", "skills")
	for _, name := range []string{"unpx-only", "npx-only", "shared-skill", "ponytail"} {
		writeInventorySkill(t, store, name)
	}
	if err := os.MkdirAll(filepath.Join(store, "not-a-skill"), 0o755); err != nil {
		t.Fatal(err)
	}

	unpxLock := `{"version":1,"skills":{
		"unpx-only":{"source":"acme/unpx","sourceType":"github","agents":["claude-code"]},
		"shared-skill":{"source":"acme/shared","sourceType":"github","agents":["codex"]},
		"missing-unpx":{"source":"acme/missing-unpx","sourceType":"github"},
		"shared-missing":{"source":"acme/shared-missing","sourceType":"github"}
	}}`
	unpxPath := filepath.Join(state, "unpx", ".unpx-lock.json")
	if err := os.MkdirAll(filepath.Dir(unpxPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unpxPath, []byte(unpxLock), 0o644); err != nil {
		t.Fatal(err)
	}
	npxLock := `{"version":3,"skills":{
		"npx-only":{"source":"acme/npx","sourceType":"github"},
		"shared-skill":{"source":"acme/shared-npx","sourceType":"github"},
		"missing-npx":{"source":"acme/missing-npx","sourceType":"github"},
		"shared-missing":{"source":"acme/shared-missing-npx","sourceType":"github"}
	}}`
	npxPath := filepath.Join(state, "skills", ".skill-lock.json")
	if err := os.MkdirAll(filepath.Dir(npxPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(npxPath, []byte(npxLock), 0o644); err != nil {
		t.Fatal(err)
	}

	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWD) })
	return home
}

func TestListCanonicalInventoryGlobal(t *testing.T) {
	setupGlobalInventory(t)
	var out, errOut bytes.Buffer
	if code := Main([]string{"list", "--global"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}

	path := func(name string) string {
		return "~" + string(os.PathSeparator) + filepath.Join(".agents", "skills", name)
	}
	want := "Tracked: in the lock file, on disk\n" +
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
	if got := out.String(); got != want {
		t.Errorf("output mismatch\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}

	out.Reset()
	if code := Main([]string{"list", "--global", "--json"}, &out, &errOut); code != ExitOK {
		t.Fatalf("json exit = %d, stderr = %q", code, errOut.String())
	}
	var rows []map[string]any
	if err := json.Unmarshal(out.Bytes(), &rows); err != nil {
		t.Fatalf("json parse: %v", err)
	}
	if len(rows) != 9 {
		t.Fatalf("row count = %d, want 9", len(rows))
	}
	for _, row := range rows {
		if row["scope"] != "global" {
			t.Errorf("scope = %v, want global", row["scope"])
		}
	}
}
