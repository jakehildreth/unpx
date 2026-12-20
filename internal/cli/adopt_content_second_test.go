package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unpx/internal/lock"
	"unpx/internal/uplock"
)

func readAdoptSecondFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func mustAdoptSecondHash(t *testing.T, path string) string {
	t.Helper()
	hash, err := computeHash(path)
	if err != nil {
		t.Fatal(err)
	}
	return hash
}

func TestAdoptRecoveryRejectsConflictingPreserveDecision(t *testing.T) {
	local := "local"
	fixture := writeAdoptRecoveryFixture(t, "pdf", "remote", &local, false, false)
	chdir(t, fixture.project)
	before := readAdoptSecondFile(t, filepath.Join(fixture.canonical, "SKILL.md"))
	var out, errOut bytes.Buffer
	code := Main([]string{"adopt", "pdf", "-p", "-y", "--content", "pdf=preserve", "--json"}, &out, &errOut)
	if code != ExitUsage {
		t.Fatalf("conflicting recovery decision exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	var envelope adoptEnvelope
	if err := json.Unmarshal(out.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if len(envelope.Errors) != 1 || envelope.Errors[0].Code != "inapplicable-input-key" {
		t.Fatalf("conflicting recovery errors = %+v", envelope.Errors)
	}
	if got := readAdoptSecondFile(t, filepath.Join(fixture.canonical, "SKILL.md")); got != before {
		t.Fatal("conflicting preserve decision changed canonical content")
	}
	if _, err := os.Stat(fixture.metadataPath); err != nil {
		t.Fatal("conflicting preserve decision changed recovery metadata")
	}
}

func TestAdoptRecoveryPreservesEditedBackupBeforeCleanup(t *testing.T) {
	local := "local"
	fixture := writeAdoptRecoveryFixture(t, "pdf", "remote", &local, true, false)
	if err := os.WriteFile(filepath.Join(fixture.backup, "SKILL.md"), []byte("edited backup"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json"}, &out, &errOut); code != ExitError {
		t.Fatalf("edited backup exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	if got := readAdoptSecondFile(t, filepath.Join(fixture.backup, "SKILL.md")); got != "edited backup" {
		t.Fatal("edited backup was deleted or overwritten")
	}
	if _, err := os.Stat(fixture.metadataPath); err != nil {
		t.Fatal("edited backup metadata was removed")
	}
}

func TestAdoptRecoveryRetriesQuarantinedAppliedContent(t *testing.T) {
	local := "local"
	fixture := writeAdoptRecoveryFixture(t, "pdf", "remote", &local, true, false)
	quarantine := fixture.backup + ".applied"
	if err := os.Rename(fixture.canonical, quarantine); err != nil {
		t.Fatal(err)
	}
	candidate := &adoptCandidate{Name: "pdf", Scope: "project", Origin: "untracked", CanonicalPath: fixture.canonical, RecoveryPath: fixture.metadataPath}
	outcome, recoverErr := recoverAdoptBackup(candidate)
	if recoverErr != nil {
		t.Fatalf("quarantine recovery error = %+v", recoverErr)
	}
	if outcome.state != "restored" || readAdoptSecondFile(t, filepath.Join(fixture.canonical, "SKILL.md")) != "---\nname: pdf\ndescription: Local\n---\nold\n" {
		t.Fatalf("quarantine recovery outcome = %+v", outcome)
	}
	for _, path := range []string{quarantine, fixture.backup, fixture.metadataPath} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("recovery artifact %s remains: %v", path, err)
		}
	}
}

func TestAdoptReplacementMetadataCreationIsAtomicAndRetryable(t *testing.T) {
	project, _, _ := setupAdoptContentMismatchProject(t)
	chdir(t, project)
	original := adoptContentOps
	t.Cleanup(func() { adoptContentOps = original })
	calls := 0
	adoptContentOps.writeFile = func(path string, data []byte, mode os.FileMode) error {
		calls++
		if calls == 1 {
			if filepath.Ext(path) != ".tmp" {
				t.Errorf("metadata write path = %q, want same-directory temporary file", path)
			}
			if err := os.WriteFile(path, data[:len(data)/2], mode); err != nil {
				t.Fatal(err)
			}
			return errors.New("interrupted metadata creation")
		}
		return os.WriteFile(path, data, mode)
	}
	var out, errOut bytes.Buffer
	args := []string{"adopt", "pdf", "-p", "-y", "--json", "--content", "pdf=replace"}
	if code := Main(args, &out, &errOut); code != ExitError {
		t.Fatalf("interrupted metadata exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	matches, err := filepath.Glob(filepath.Join(project, ".agents", "skills", adoptBackupDirName, "*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 0 {
		t.Fatalf("interrupted metadata left recovery artifacts: %v", matches)
	}
	out.Reset()
	errOut.Reset()
	if code := Main(args, &out, &errOut); code != ExitOK {
		t.Fatalf("metadata retry exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	matches, err = filepath.Glob(filepath.Join(project, ".agents", "skills", adoptBackupDirName, "*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 0 {
		t.Fatalf("successful retry left recovery artifacts: %v", matches)
	}
}

func TestAdoptFinalVerificationRejectsWrongOwnershipRecord(t *testing.T) {
	project, _, _ := setupAdoptContentMismatchProject(t)
	chdir(t, project)
	original := adoptLockWrites
	t.Cleanup(func() { adoptLockWrites = original })
	adoptLockWrites.unpx = func(path string, file *lock.File) error {
		entry := file.Skills["pdf"]
		entry.Source = "wrong/repo"
		entry.SkillPath = "wrong/path"
		file.Skills["pdf"] = entry
		return lock.Write(path, file)
	}
	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json", "--content", "pdf=replace"}, &out, &errOut); code != ExitError {
		t.Fatalf("wrong ownership record exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	if got := readAdoptSecondFile(t, filepath.Join(project, ".agents", "skills", "pdf", "SKILL.md")); got != "---\nname: pdf\ndescription: Local\n---\n" {
		t.Fatal("wrong ownership record prevented local content rollback")
	}
}

func TestAdoptRecoveryRejectsMismatchedOwnershipRecord(t *testing.T) {
	local := "local"
	fixture := writeAdoptRecoveryFixture(t, "pdf", "remote", &local, true, false)
	unpxPath, err := lockPath(false)
	if err != nil {
		t.Fatal(err)
	}
	file, err := lock.Read(unpxPath)
	if err != nil {
		t.Fatal(err)
	}
	entry := file.Skills["pdf"]
	entry.Source = "wrong/repo"
	file.Skills["pdf"] = entry
	if err := lock.Write(unpxPath, file); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json"}, &out, &errOut); code != ExitError {
		t.Fatalf("mismatched recovery record exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	if _, err := os.Stat(fixture.backup); err != nil {
		t.Fatal("mismatched recovery record removed backup")
	}
}

func TestAdoptRollbackDeleteAppliedErrorStillRestoresContent(t *testing.T) {
	project, _, _ := setupAdoptContentMismatchProject(t)
	chdir(t, project)
	original := adoptLockWrites
	originalHash := adoptContentHash
	t.Cleanup(func() { adoptLockWrites = original; adoptContentHash = originalHash })
	canonical := filepath.Join(project, ".agents", "skills", "pdf")
	hashCalls := 0
	adoptContentHash = func(path string) (string, error) {
		if adoptPathIdentity(path) == adoptPathIdentity(canonical) {
			hashCalls++
			if hashCalls == 3 {
				return strings.Repeat("f", 64), nil
			}
		}
		return originalHash(path)
	}
	calls := 0
	adoptLockWrites.unpx = func(path string, file *lock.File) error {
		calls++
		if calls == 2 {
			if err := lock.Write(path, file); err != nil {
				t.Fatal(err)
			}
			return errors.New("delete applied then error")
		}
		return lock.Write(path, file)
	}
	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json", "--content", "pdf=replace"}, &out, &errOut); code != ExitError {
		t.Fatalf("rollback write error exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	var envelope adoptEnvelope
	if err := json.Unmarshal(out.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	result := envelope.Results[0]
	if result.OwnershipResult == nil || *result.OwnershipResult != "rolled-back" || result.Error == nil || result.Error.Code == "ownership-rollback-failed" {
		t.Fatalf("rollback write result = %+v", result)
	}
	if got := readAdoptSecondFile(t, filepath.Join(project, ".agents", "skills", "pdf", "SKILL.md")); got != "---\nname: pdf\ndescription: Local\n---\n" {
		t.Fatal("delete-applied error skipped content rollback")
	}
}

func TestAdoptRecoveryUsesExactLockAndOwnershipErrors(t *testing.T) {
	local := "local"
	fixture := writeAdoptRecoveryFixture(t, "pdf", "remote", &local, true, true)
	candidate := &adoptCandidate{Name: "pdf", Scope: "project", Origin: "untracked", CanonicalPath: fixture.canonical, RecoveryPath: fixture.metadataPath}
	originalAcquire := adoptLockAcquires
	originalReads := adoptLockReads
	t.Cleanup(func() { adoptLockAcquires = originalAcquire; adoptLockReads = originalReads })
	adoptLockAcquires.unpx = func(string) (func(), error) { return nil, errors.New("held") }
	_, acquireErr := recoverAdoptBackup(candidate)
	if acquireErr == nil || acquireErr.Code != "lock-acquire-failed" || acquireErr.Message != `failed to acquire ownership locks for "project:untracked:pdf": held` {
		t.Fatalf("acquire error = %+v", acquireErr)
	}
	adoptLockAcquires = originalAcquire
	adoptLockReads.unpx = func(string) (*lock.File, error) { return nil, errors.New("bad unpx") }
	_, readErr := recoverAdoptBackup(candidate)
	if readErr == nil || readErr.Code != "lock-read-failed" || readErr.Message != `failed to read unpx lock for "project:untracked:pdf": bad unpx` {
		t.Fatalf("read error = %+v", readErr)
	}
}

func TestAdoptRecoveryRejectsSymlinkedBackupRoot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires additional Windows privileges")
	}
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	store := filepath.Join(project, ".agents", "skills")
	if err := os.MkdirAll(store, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	sentinel := filepath.Join(outside, "sentinel")
	if err := os.WriteFile(sentinel, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(store, adoptBackupDirName)); err != nil {
		t.Fatal(err)
	}
	if _, err := discoverAdoptRecoveryPaths(false); err == nil {
		t.Fatal("symlinked backup root was accepted")
	}
	if got := readAdoptSecondFile(t, sentinel); got != "keep" {
		t.Fatal("external sentinel changed")
	}
}

func TestAdoptReplacementRechecksCanonicalDuringMetadataWrite(t *testing.T) {
	project, _, _ := setupAdoptContentMismatchProject(t)
	chdir(t, project)
	canonical := filepath.Join(project, ".agents", "skills", "pdf")
	original := adoptContentOps
	t.Cleanup(func() { adoptContentOps = original })
	adoptContentOps.writeFile = func(path string, data []byte, mode os.FileMode) error {
		if err := os.WriteFile(filepath.Join(canonical, "SKILL.md"), []byte("edited during metadata write"), 0o644); err != nil {
			t.Fatal(err)
		}
		return os.WriteFile(path, data, mode)
	}
	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json", "--content", "pdf=replace"}, &out, &errOut); code != ExitError {
		t.Fatalf("metadata-write edit exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	if got := readAdoptSecondFile(t, filepath.Join(canonical, "SKILL.md")); got != "edited during metadata write" {
		t.Fatal("metadata-write edit was replaced")
	}
	entries, err := os.ReadDir(filepath.Join(project, ".agents", "skills", adoptBackupDirName))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("metadata-write edit left recovery artifacts: %v", entries)
	}
}

func TestAdoptRollbackRechecksCanonicalAfterBackupHash(t *testing.T) {
	project, _, _ := setupAdoptContentMismatchProject(t)
	chdir(t, project)
	canonical := filepath.Join(project, ".agents", "skills", "pdf")
	candidate := &adoptCandidate{Name: "pdf", Scope: "project", Origin: "untracked", CanonicalPath: canonical}
	resolution := adoptResolution{Source: "owner/repo", Path: "skills/pdf", LocalHash: mustAdoptSecondHash(t, canonical), Hash: strings.Repeat("a", 64)}
	replacement, err := adoptReplacementPaths(candidate, resolution)
	if err != nil {
		t.Fatal(err)
	}
	if err := ensureAdoptBackupRoot(filepath.Dir(replacement.backupPath)); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(canonical, replacement.backupPath); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(canonical, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(canonical, "SKILL.md"), []byte("remote"), 0o644); err != nil {
		t.Fatal(err)
	}
	remoteHash := mustAdoptSecondHash(t, canonical)
	replacement.metadata.RemoteHash = remoteHash
	resolution.Hash = remoteHash
	originalHash := adoptContentHash
	t.Cleanup(func() { adoptContentHash = originalHash })
	edited := false
	adoptContentHash = func(path string) (string, error) {
		hash, err := computeHash(path)
		if err == nil && adoptPathIdentity(path) == adoptPathIdentity(replacement.backupPath) && !edited {
			edited = true
			if err := os.WriteFile(filepath.Join(canonical, "SKILL.md"), []byte("edited during backup hash"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return hash, err
	}
	rollbackErr := replacement.rollback(candidate, resolution)
	if rollbackErr == nil || !edited {
		t.Fatalf("backup-hash edit rollback error = %+v, edited = %v", rollbackErr, edited)
	}
	if got := readAdoptSecondFile(t, filepath.Join(canonical, "SKILL.md")); got != "edited during backup hash" {
		t.Fatal("backup-hash edit was deleted")
	}
	if _, err := os.Stat(replacement.backupPath); err != nil {
		t.Fatal("backup was removed after canonical changed")
	}
}

func TestAdoptRecoveryExactWriteAndVerificationErrors(t *testing.T) {
	local := "local"
	fixture := writeAdoptRecoveryFixture(t, "pdf", "remote", &local, true, true)
	candidate := &adoptCandidate{Name: "pdf", Scope: "project", Origin: "untracked", CanonicalPath: fixture.canonical, RecoveryPath: fixture.metadataPath}
	originalWrites := adoptLockWrites
	t.Cleanup(func() { adoptLockWrites = originalWrites })
	adoptLockWrites.npx = func(string, *uplock.RawFile) error { return errors.New("npx write failed") }
	_, writeErr := recoverAdoptBackup(candidate)
	if writeErr == nil || writeErr.Code != "lock-write-failed" || writeErr.Message != `failed to write npx lock for "project:untracked:pdf": npx write failed` {
		t.Fatalf("write error = %+v", writeErr)
	}
	if writeErr.Details["operation"] == nil || writeErr.Details["inconsistencies"] == nil {
		t.Fatalf("write error details = %+v", writeErr.Details)
	}
}

func TestAdoptRecoveryOwnershipVerificationMessage(t *testing.T) {
	local := "local"
	fixture := writeAdoptRecoveryFixture(t, "pdf", "remote", &local, true, false)
	unpxPath, err := lockPath(false)
	if err != nil {
		t.Fatal(err)
	}
	file, err := lock.Read(unpxPath)
	if err != nil {
		t.Fatal(err)
	}
	entry := file.Skills["pdf"]
	entry.SkillPath = "wrong"
	file.Skills["pdf"] = entry
	if err := lock.Write(unpxPath, file); err != nil {
		t.Fatal(err)
	}
	candidate := &adoptCandidate{Name: "pdf", Scope: "project", Origin: "untracked", CanonicalPath: fixture.canonical, RecoveryPath: fixture.metadataPath}
	_, verifyErr := recoverAdoptBackup(candidate)
	want := fmt.Sprintf(`failed to verify ownership for %q: unpx ownership record does not match the interrupted replacement`, candidate.Selector())
	if verifyErr == nil || verifyErr.Code != "ownership-verification-failed" || verifyErr.Message != want {
		t.Fatalf("verification error = %+v, want %q", verifyErr, want)
	}
}
