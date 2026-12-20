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
	"unpx/internal/lock"
	"unpx/internal/prompt"
	"unpx/internal/uplock"
)

type adoptRecoveryFixture struct {
	project      string
	store        string
	canonical    string
	backup       string
	metadataPath string
	localHash    string
	remoteHash   string
}

func writeAdoptRecoveryFixture(t *testing.T, name, current string, backup *string, unpxOwned, npxOwned bool) adoptRecoveryFixture {
	t.Helper()
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	return writeAdoptRecoveryFixtureAt(t, false, name, current, backup, unpxOwned, npxOwned)
}

func writeAdoptRecoveryFixtureAt(t *testing.T, global bool, name, current string, backup *string, unpxOwned, npxOwned bool) adoptRecoveryFixture {
	t.Helper()
	project, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	store, err := canonicalSkillsDir(global)
	if err != nil {
		t.Fatal(err)
	}
	localDir := filepath.Join(t.TempDir(), "local")
	remoteDir := filepath.Join(t.TempDir(), "remote")
	writeAdoptSkill(t, filepath.Dir(localDir), filepath.Base(localDir), "---\nname: "+name+"\ndescription: Local\n---\nold\n")
	writeAdoptSkill(t, filepath.Dir(remoteDir), filepath.Base(remoteDir), "---\nname: "+name+"\ndescription: Remote\n---\nnew\n")
	localHash, err := computeHash(localDir)
	if err != nil {
		t.Fatal(err)
	}
	remoteHash, err := computeHash(remoteDir)
	if err != nil {
		t.Fatal(err)
	}
	canonical := filepath.Join(store, name)
	writeRecoveryContent := func(path, content string) {
		t.Helper()
		switch content {
		case "missing":
		case "local", "remote":
			sourceDir := localDir
			if content == "remote" {
				sourceDir = remoteDir
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := copyTreeForAdd(sourceDir, path); err != nil {
				t.Fatal(err)
			}
		default:
			if err := os.MkdirAll(path, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(path, "SKILL.md"), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	writeRecoveryContent(canonical, current)
	backupRoot := filepath.Join(store, adoptBackupDirName)
	backupPath := filepath.Join(backupRoot, name+"-"+localHash[:16])
	if backup != nil {
		writeRecoveryContent(backupPath, *backup)
	}
	metadata := map[string]any{
		"skillName": name, "canonicalPath": canonical,
		"localHash": localHash, "remoteHash": remoteHash,
		"source": "owner/repo", "skillPath": "skills/" + name,
	}
	data, err := json.Marshal(metadata)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(backupRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	metadataPath := backupPath + ".json"
	if err := os.WriteFile(metadataPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if unpxOwned {
		unpxPath, err := lockPath(global)
		if err != nil {
			t.Fatal(err)
		}
		if err := lock.Write(unpxPath, &lock.File{Skills: map[string]lock.Entry{name: {
			Source: "owner/repo", SourceType: "github", SkillPath: "skills/" + name,
			ComputedHash: remoteHash, RemoteHash: remoteHash, Mode: lock.ModeSymlink,
		}}}); err != nil {
			t.Fatal(err)
		}
	}
	if npxOwned {
		raw := json.RawMessage(`{"source":"owner/repo","sourceType":"github","skillPath":"skills/` + name + `","skillName":"` + name + `","installMode":"symlink","computedHash":"` + remoteHash + `"}`)
		npxPath, err := adoptNpxLockPath(global)
		if err != nil {
			t.Fatal(err)
		}
		version := 2
		if global {
			version = 3
		}
		if err := uplock.WriteRaw(npxPath, &uplock.RawFile{Version: version, Skills: map[string]json.RawMessage{name: raw}}); err != nil {
			t.Fatal(err)
		}
	}
	return adoptRecoveryFixture{project: project, store: store, canonical: canonical, backup: backupPath, metadataPath: metadataPath, localHash: localHash, remoteHash: remoteHash}
}

func TestAdoptReplacementRechecksCanonicalAfterStaging(t *testing.T) {
	project, _, _ := setupAdoptContentMismatchProject(t)
	original := adoptContentOps
	t.Cleanup(func() { adoptContentOps = original })
	adoptContentOps.stage = func(sourceDir, storeDir string) (string, error) {
		if err := os.WriteFile(filepath.Join(project, ".agents", "skills", "pdf", "SKILL.md"), []byte("edited during staging"), 0o644); err != nil {
			t.Fatal(err)
		}
		return original.stage(sourceDir, storeDir)
	}
	var out, errOut bytes.Buffer
	args := []string{"adopt", "pdf", "-p", "-y", "--json", "--source", "pdf=owner/repo", "--path", "pdf=skills/pdf", "--content", "pdf=replace"}
	if code := Main(args, &out, &errOut); code != ExitError {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	if envelope.Results[0].Error.Code != "content-apply-failed" {
		t.Fatalf("after-staging result = %+v", envelope.Results[0])
	}
	data, err := os.ReadFile(filepath.Join(project, ".agents", "skills", "pdf", "SKILL.md"))
	if err != nil || string(data) != "edited during staging" {
		t.Errorf("after-staging edit = %q, %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(project, ".agents", "skills", adoptBackupDirName)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("unexpected backup after changed canonical: %v", err)
	}
}

func TestAdoptReplacementPreservesExternalSymlinkTarget(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires additional Windows privileges")
	}
	project, _, _ := setupAdoptContentMismatchProject(t)
	canonical := filepath.Join(project, ".agents", "skills", "pdf")
	external := t.TempDir()
	if err := os.RemoveAll(canonical); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, canonical); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(external, "SKILL.md"), []byte("---\nname: pdf\ndescription: External\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	args := []string{"adopt", "pdf", "-p", "-y", "--json", "--source", "pdf=owner/repo", "--path", "pdf=skills/pdf", "--content", "pdf=replace"}
	if code := Main(args, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	data, err := os.ReadFile(filepath.Join(external, "SKILL.md"))
	if err != nil || !strings.Contains(string(data), "External") {
		t.Errorf("external target changed = %q, %v", data, err)
	}
	info, err := os.Lstat(canonical)
	if err != nil || !info.IsDir() {
		t.Errorf("canonical lexical entry = %+v, %v", info, err)
	}
}

func TestAdoptRecoveryRejectsCraftedCanonicalPath(t *testing.T) {
	local := "local"
	fixture := writeAdoptRecoveryFixture(t, "pdf", "remote", &local, false, false)
	outside := t.TempDir()
	sentinel := filepath.Join(outside, "keep.txt")
	if err := os.WriteFile(sentinel, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	var metadata map[string]any
	data, err := os.ReadFile(fixture.metadataPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &metadata); err != nil {
		t.Fatal(err)
	}
	metadata["canonicalPath"] = outside
	data, _ = json.Marshal(metadata)
	if err := os.WriteFile(fixture.metadataPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json"}, &out, &errOut); code != ExitError {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Errorf("crafted outside path was touched: %v", err)
	}
	if _, err := os.Stat(fixture.metadataPath); err != nil {
		t.Errorf("crafted recovery metadata removed: %v", err)
	}
}

func TestAdoptRecoveryPreservesUnrecognizedInterruptedEdit(t *testing.T) {
	local := "local"
	fixture := writeAdoptRecoveryFixture(t, "pdf", "edited while interrupted", &local, false, false)
	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json"}, &out, &errOut); code != ExitError {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	if envelope.Results[0].Error.Code != "content-rollback-failed" {
		t.Fatalf("interrupted edit result = %+v", envelope.Results[0])
	}
	data, err := os.ReadFile(filepath.Join(fixture.canonical, "SKILL.md"))
	if err != nil || string(data) != "edited while interrupted" {
		t.Errorf("unrecognized edit = %q, %v", data, err)
	}
	if _, err := os.Stat(fixture.backup); err != nil {
		t.Errorf("backup removed after conflict: %v", err)
	}
}

func TestAdoptRecoveryMissingBackupTerminalStates(t *testing.T) {
	t.Run("completed remote", func(t *testing.T) {
		fixture := writeAdoptRecoveryFixture(t, "pdf", "remote", nil, true, false)
		var out, errOut bytes.Buffer
		if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json"}, &out, &errOut); code != ExitOK {
			t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
		}
		if _, err := os.Stat(fixture.metadataPath); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("completed metadata remains: %v", err)
		}
	})
	t.Run("restored local removes stale ownership", func(t *testing.T) {
		fixture := writeAdoptRecoveryFixture(t, "pdf", "local", nil, true, false)
		original := adoptContentOps
		t.Cleanup(func() { adoptContentOps = original })
		adoptContentOps.stage = func(_, _ string) (string, error) { return "", errors.New("stop after recovery") }
		var out, errOut bytes.Buffer
		if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json"}, &out, &errOut); code != ExitError {
			t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
		}
		unpxLock, err := lock.Read(filepath.Join(fixture.project, "unpx-lock.json"))
		if err != nil {
			t.Fatal(err)
		}
		if _, exists := unpxLock.Skills["pdf"]; exists {
			t.Errorf("stale unpx ownership remains after restored local content")
		}
		if _, err := os.Stat(fixture.metadataPath); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("restored metadata remains: %v", err)
		}
	})
}

func TestAdoptRecoveryWaitsForBothLocksAndPreservesUnrelatedRecords(t *testing.T) {
	local := "local"
	fixture := writeAdoptRecoveryFixture(t, "pdf", "remote", &local, true, false)
	original := adoptLockAcquires
	t.Cleanup(func() { adoptLockAcquires = original })
	called := false
	adoptLockAcquires.npx = func(string) (func(), error) {
		called = true
		return nil, errors.New("concurrent npx writer")
	}
	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json"}, &out, &errOut); code != ExitError {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	if !called {
		t.Error("recovery did not acquire the npx mutex")
	}
	if _, err := os.Stat(fixture.backup); err != nil {
		t.Errorf("backup changed while npx mutex held: %v", err)
	}
}

func TestAdoptRecoveryDefersMutationUntilConfirmation(t *testing.T) {
	for _, mode := range []string{"cancel", "decline"} {
		t.Run(mode, func(t *testing.T) {
			local := "local"
			fixture := writeAdoptRecoveryFixture(t, "pdf", "remote", &local, false, false)
			picker := &fakeAdoptPicker{scope: "project", selections: []string{"project:untracked:pdf"}, confirmed: mode != "decline"}
			if mode == "cancel" {
				picker.selectErr = prompt.ErrCancelled
			}
			useFakeAdoptInteraction(t, picker)
			var out, errOut bytes.Buffer
			if code := Main([]string{"adopt"}, &out, &errOut); code != ExitOK {
				t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
			}
			if _, err := os.Stat(fixture.backup); err != nil {
				t.Errorf("backup changed before confirmation: %v", err)
			}
			if _, err := os.Stat(fixture.metadataPath); err != nil {
				t.Errorf("metadata changed before confirmation: %v", err)
			}
		})
	}
}

func TestAdoptRecoveryFailureContinuesIndependentCandidates(t *testing.T) {
	local := "local"
	bad := writeAdoptRecoveryFixture(t, "bad", "unrecognized", &local, false, false)
	good := writeAdoptRecoveryFixtureAt(t, false, "good", "remote", &local, true, false)
	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "--all", "-p", "-y", "--json"}, &out, &errOut); code != ExitError {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	if len(envelope.Errors) != 0 || envelope.Summary.Adopted != 1 || envelope.Summary.Failed != 1 {
		t.Fatalf("recovery continuation envelope = %+v", envelope)
	}
	if _, err := os.Stat(good.metadataPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("independent completed recovery metadata remains: %v", err)
	}
	if _, err := os.Stat(bad.backup); err != nil {
		t.Errorf("failed recovery backup was removed: %v", err)
	}
}

func stubAdoptRecoveryRemote(t *testing.T, name string) {
	t.Helper()
	payload := tarGzForAdd(t, "repo-main", map[string]string{"skills/" + name + "/SKILL.md": "---\nname: " + name + "\ndescription: Remote\n---\nnew\n"})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(payload) }))
	t.Cleanup(server.Close)
	t.Cleanup(stubFetchClient(server))
}

func TestAdoptInteractiveRecoveryUsesSelectedScopes(t *testing.T) {
	t.Run("project", func(t *testing.T) {
		local := "local"
		fixture := writeAdoptRecoveryFixture(t, "pdf", "remote", &local, true, false)
		picker := &fakeAdoptPicker{scope: "project", selections: []string{"project:untracked:pdf"}, confirmed: true}
		useFakeAdoptInteraction(t, picker)
		var out, errOut bytes.Buffer
		if code := Main([]string{"adopt"}, &out, &errOut); code != ExitOK {
			t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
		}
		if _, err := os.Stat(fixture.metadataPath); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("project recovery metadata remains: %v", err)
		}
	})
	t.Run("both", func(t *testing.T) {
		local := "local"
		projectFixture := writeAdoptRecoveryFixture(t, "pdf", "remote", &local, true, false)
		globalFixture := writeAdoptRecoveryFixtureAt(t, true, "pdf", "remote", &local, true, false)
		picker := &fakeAdoptPicker{scope: "both", selections: []string{"project:untracked:pdf", "global:untracked:pdf"}, confirmed: true}
		useFakeAdoptInteraction(t, picker)
		var out, errOut bytes.Buffer
		if code := Main([]string{"adopt"}, &out, &errOut); code != ExitOK {
			t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
		}
		for _, fixture := range []adoptRecoveryFixture{projectFixture, globalFixture} {
			if _, err := os.Stat(fixture.metadataPath); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("both-scope recovery metadata remains at %s: %v", fixture.metadataPath, err)
			}
		}
	})
}

func TestAdoptRecoveryUsageErrorMakesNoChanges(t *testing.T) {
	local := "local"
	fixture := writeAdoptRecoveryFixture(t, "pdf", "remote", &local, false, false)
	var out, errOut bytes.Buffer
	args := []string{"adopt", "pdf", "-p", "-y", "--json", "--source", "other=owner/repo"}
	if code := Main(args, &out, &errOut); code != ExitUsage {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	for _, path := range []string{fixture.backup, fixture.metadataPath, fixture.canonical} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("usage error changed recovery path %s: %v", path, err)
		}
	}
}

func TestAdoptContentRemovalFailureReportsDetailsAndRetries(t *testing.T) {
	project, canonical, _ := setupAdoptContentMismatchProject(t)
	originalWrites := adoptLockWrites
	originalOps := adoptContentOps
	t.Cleanup(func() { adoptLockWrites = originalWrites; adoptContentOps = originalOps })
	writes := 0
	adoptLockWrites.unpx = func(path string, file *lock.File) error {
		writes++
		if writes == 1 {
			if err := lock.Write(path, file); err != nil {
				return err
			}
			return errors.New("injected write-after-apply")
		}
		return lock.Write(path, file)
	}
	adoptContentOps.rename = func(oldPath, newPath string) error {
		if adoptPathIdentity(oldPath) == adoptPathIdentity(canonical) && strings.HasSuffix(newPath, ".applied") {
			return errors.New("injected content removal failure")
		}
		return os.Rename(oldPath, newPath)
	}
	args := []string{"adopt", "pdf", "-p", "-y", "--json", "--content", "pdf=replace"}
	var out, errOut bytes.Buffer
	if code := Main(args, &out, &errOut); code != ExitError {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	result := envelope.Results[0]
	if result.Error.Code != "content-rollback-failed" || result.Error.Details["operation"] != "quarantine applied canonical content" {
		t.Fatalf("content removal failure = %+v", result)
	}
	rawInconsistencies, err := json.Marshal(result.Error.Details["inconsistencies"])
	if err != nil {
		t.Fatal(err)
	}
	var inconsistencies []adoptInconsistency
	if err := json.Unmarshal(rawInconsistencies, &inconsistencies); err != nil || len(inconsistencies) == 0 {
		t.Fatalf("content removal inconsistencies = %#v", result.Error.Details["inconsistencies"])
	}
	adoptContentOps.rename = os.Rename
	out.Reset()
	errOut.Reset()
	if code := Main(args, &out, &errOut); code != ExitOK {
		t.Fatalf("retry exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	entries, err := os.ReadDir(filepath.Join(project, ".agents", "skills", adoptBackupDirName))
	if err != nil && !errors.Is(err, os.ErrNotExist) || err == nil && len(entries) > 0 {
		t.Errorf("successful retry left recovery backups: entries = %v, err = %v", entries, err)
	}
}

func TestAdoptContentRollbackTextPrintsRemainingInconsistency(t *testing.T) {
	_, canonical, _ := setupAdoptContentMismatchProject(t)
	originalWrites := adoptLockWrites
	originalOps := adoptContentOps
	t.Cleanup(func() { adoptLockWrites = originalWrites; adoptContentOps = originalOps })
	writes := 0
	adoptLockWrites.unpx = func(path string, file *lock.File) error {
		writes++
		if writes == 1 {
			if err := lock.Write(path, file); err != nil {
				return err
			}
			return errors.New("injected write-after-apply")
		}
		return lock.Write(path, file)
	}
	adoptContentOps.rename = func(oldPath, newPath string) error {
		if adoptPathIdentity(oldPath) == adoptPathIdentity(canonical) && strings.HasSuffix(newPath, ".applied") {
			return errors.New("injected content removal failure")
		}
		return os.Rename(oldPath, newPath)
	}
	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "pdf", "-p", "-y", "--content", "pdf=replace"}, &out, &errOut); code != ExitError {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), "remaining inconsistency: applied remote content remains") {
		t.Errorf("missing remaining-inconsistency line: %q", out.String())
	}
}

func TestAdoptPostWriteLockReadFailureRecoversOnRetry(t *testing.T) {
	_, _, _ = setupAdoptContentMismatchProject(t)
	originalReads := adoptLockReads
	originalWrites := adoptLockWrites
	t.Cleanup(func() { adoptLockReads = originalReads; adoptLockWrites = originalWrites })
	wrote := false
	adoptLockWrites.unpx = func(path string, file *lock.File) error {
		if err := lock.Write(path, file); err != nil {
			return err
		}
		wrote = true
		return nil
	}
	adoptLockReads.unpx = func(path string) (*lock.File, error) {
		if wrote {
			wrote = false
			return nil, errors.New("injected post-write read failure")
		}
		return lock.Read(path)
	}
	args := []string{"adopt", "pdf", "-p", "-y", "--json", "--content", "pdf=replace"}
	var out, errOut bytes.Buffer
	if code := Main(args, &out, &errOut); code != ExitError {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	adoptLockReads = originalReads
	out.Reset()
	errOut.Reset()
	if code := Main(args, &out, &errOut); code != ExitOK {
		t.Fatalf("retry exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
}

func TestAdoptFinalCanonicalVerificationFailureRollsBack(t *testing.T) {
	project, canonical, _ := setupAdoptContentMismatchProject(t)
	originalWrites := adoptLockWrites
	originalHash := adoptContentHash
	t.Cleanup(func() { adoptLockWrites = originalWrites; adoptContentHash = originalHash })
	wrote := false
	writes := 0
	adoptLockWrites.unpx = func(path string, file *lock.File) error {
		if err := lock.Write(path, file); err != nil {
			return err
		}
		writes++
		if writes == 1 {
			wrote = true
		}
		return nil
	}
	adoptContentHash = func(path string) (string, error) {
		if wrote {
			wrote = false
			return "", errors.New("injected final canonical verification failure")
		}
		return originalHash(path)
	}
	var out, errOut bytes.Buffer
	args := []string{"adopt", "pdf", "-p", "-y", "--json", "--content", "pdf=replace"}
	if code := Main(args, &out, &errOut); code != ExitError {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	data, err := os.ReadFile(filepath.Join(canonical, "SKILL.md"))
	if err != nil || !strings.Contains(string(data), "description: Local") {
		t.Errorf("final verification failure did not restore local content: %q, %v", data, err)
	}
	unpxLock, err := lock.Read(filepath.Join(project, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, recorded := unpxLock.Skills["pdf"]; recorded {
		t.Error("final verification failure left unpx ownership")
	}
}

func TestAdoptBackupAndMetadataCleanupFailuresRetry(t *testing.T) {
	for _, target := range []string{"backup", "metadata"} {
		t.Run(target, func(t *testing.T) {
			project, _, _ := setupAdoptContentMismatchProject(t)
			originalOps := adoptContentOps
			t.Cleanup(func() { adoptContentOps = originalOps })
			failed := false
			adoptContentOps.removeAll = func(path string) error {
				isBackup := strings.Contains(path, adoptBackupDirName) && !strings.HasSuffix(path, ".json")
				isMetadata := strings.Contains(path, adoptBackupDirName) && strings.HasSuffix(path, ".json")
				if !failed && (target == "backup" && isBackup || target == "metadata" && isMetadata) {
					failed = true
					return errors.New("injected cleanup failure")
				}
				return os.RemoveAll(path)
			}
			args := []string{"adopt", "pdf", "-p", "-y", "--json", "--content", "pdf=replace"}
			var out, errOut bytes.Buffer
			if code := Main(args, &out, &errOut); code != ExitError {
				t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
			}
			out.Reset()
			errOut.Reset()
			if code := Main(args, &out, &errOut); code != ExitOK {
				t.Fatalf("retry exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
			}
			entries, err := os.ReadDir(filepath.Join(project, ".agents", "skills", adoptBackupDirName))
			if err != nil && !errors.Is(err, os.ErrNotExist) || err == nil && len(entries) > 0 {
				t.Errorf("cleanup retry left backups: entries = %v, err = %v", entries, err)
			}
		})
	}
}

func TestAdoptRecoveryRestorationFailureRetries(t *testing.T) {
	local := "local"
	fixture := writeAdoptRecoveryFixture(t, "pdf", "remote", &local, false, false)
	stubAdoptRecoveryRemote(t, "pdf")
	originalOps := adoptContentOps
	t.Cleanup(func() { adoptContentOps = originalOps })
	failed := false
	adoptContentOps.rename = func(oldPath, newPath string) error {
		if !failed && oldPath == fixture.backup && newPath == fixture.canonical {
			failed = true
			return errors.New("injected restoration failure")
		}
		return os.Rename(oldPath, newPath)
	}
	args := []string{"adopt", "pdf", "-p", "-y", "--json"}
	var out, errOut bytes.Buffer
	if code := Main(args, &out, &errOut); code != ExitError {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	if _, err := os.Stat(fixture.backup); err != nil {
		t.Errorf("restoration failure lost backup: %v", err)
	}
	out.Reset()
	errOut.Reset()
	if code := Main(args, &out, &errOut); code != ExitOK {
		t.Fatalf("retry exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
}

func TestAdoptRecoveryPreservesBackupWhenFinalNpxRecordRemains(t *testing.T) {
	local := "local"
	fixture := writeAdoptRecoveryFixture(t, "pdf", "remote", &local, true, true)
	original := adoptLockWrites
	t.Cleanup(func() { adoptLockWrites = original })
	adoptLockWrites.npx = func(string, *uplock.RawFile) error { return errors.New("injected npx removal failure") }
	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json"}, &out, &errOut); code != ExitError {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	if _, err := os.Stat(fixture.backup); err != nil {
		t.Errorf("backup removed with remaining npx ownership: %v", err)
	}
}
