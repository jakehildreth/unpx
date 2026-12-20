package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unpx/internal/fetch"
	"unpx/internal/lock"
	"unpx/internal/source"
	"unpx/internal/uplock"
)

func TestAdoptReplacementMetadataTempSymlinkPreservesExternalTarget(t *testing.T) {
	_, canonical, _ := setupAdoptContentMismatchProject(t)
	localHash := mustAdoptSecondHash(t, canonical)
	remoteDir := writeAdoptSkill(t, t.TempDir(), "pdf", "---\nname: pdf\ndescription: Remote\n---\n")
	remoteHash := mustAdoptSecondHash(t, remoteDir)
	resolution := adoptResolution{Source: "owner/repo", Path: "skills/pdf", LocalHash: localHash, Hash: remoteHash}
	replacement, err := adoptReplacementPaths(&adoptCandidate{Name: "pdf", Scope: "project", Origin: "untracked", CanonicalPath: canonical}, resolution)
	if err != nil {
		t.Fatal(err)
	}
	if err := ensureAdoptBackupRoot(filepath.Dir(replacement.backupPath)); err != nil {
		t.Fatal(err)
	}
	external := filepath.Join(t.TempDir(), "sentinel")
	if err := os.WriteFile(external, []byte("preserve"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, replacement.metadataPath+".tmp"); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	_, adoptErr := applyAdoptReplacement(&adoptCandidate{Name: "pdf", Scope: "project", Origin: "untracked", CanonicalPath: canonical}, resolution, fetch.Options{}, lock.Entry{})
	if adoptErr != nil {
		t.Fatalf("exclusive random metadata creation failed: %+v", adoptErr)
	}
	if got := readAdoptSecondFile(t, external); got != "preserve" {
		t.Fatalf("external metadata temp target = %q", got)
	}
	if got := readAdoptSecondFile(t, filepath.Join(canonical, "SKILL.md")); !strings.Contains(got, "description: Remote") {
		t.Fatalf("canonical replacement did not complete safely: %q", got)
	}
}

func TestAdoptRecoveryPreparationReusesCompletePersistedEntry(t *testing.T) {
	local := "local"
	fixture := writeAdoptRecoveryFixture(t, "pdf", "local", &local, false, false)
	replacement, err := readAdoptReplacement(fixture.metadataPath, false)
	if err != nil {
		t.Fatal(err)
	}
	expected := lock.Entry{
		Source: "owner/repo", SourceURL: "https://example.test/custom/repo", SourceType: string(source.TypeGitHub),
		Ref: "main", Commit: "0123456789abcdef", SkillPath: "skills/pdf", SkillName: "pdf",
		ComputedHash: replacement.metadata.RemoteHash, RemoteHash: replacement.metadata.RemoteHash,
		Mode: lock.ModeCopy, InstallMode: "copy", Agents: []string{"claude-code", "codex"},
		AgentHashes: map[string]string{"claude-code": strings.Repeat("a", 64)},
	}
	replacement.metadata.Entry = &expected
	data, err := json.Marshal(replacement.metadata)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fixture.metadataPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	candidate := &adoptCandidate{Name: "pdf", Scope: "project", Origin: "untracked", CanonicalPath: fixture.canonical, RecoveryPath: fixture.metadataPath}
	envelope := newAdoptEnvelope()
	prepared := map[string]adoptPrepared{}
	prepareAdoptRecovery(candidate, envelope, prepared, fetch.Options{})
	got := prepared[candidate.Selector()].entry
	if !adoptLockEntriesEqual(got, expected) || got.SourceURL != expected.SourceURL || got.Ref != expected.Ref || got.Commit != expected.Commit {
		t.Fatalf("retry entry = %+v, want complete persisted entry %+v", got, expected)
	}
}

func TestAdoptRollbackVerificationReadFailureOwnershipUnknown(t *testing.T) {
	project, _, _ := setupAdoptContentMismatchProject(t)
	chdir(t, project)
	candidate := &adoptCandidate{Name: "pdf", CanonicalPath: filepath.Join(project, ".agents", "skills", "pdf"), Scope: "project", Origin: "untracked"}
	unpxPath := filepath.Join(project, "unpx-lock.json")
	observed := &lock.File{Version: 2, Skills: map[string]lock.Entry{"pdf": {Source: "owner/repo", SourceType: "github", SkillPath: "skills/pdf", ComputedHash: strings.Repeat("a", 64), RemoteHash: strings.Repeat("a", 64), Mode: lock.ModeSymlink}}}
	originalWrites, originalReads := adoptLockWrites, adoptLockReads
	t.Cleanup(func() { adoptLockWrites = originalWrites; adoptLockReads = originalReads })
	writeCalls := 0
	adoptLockWrites.unpx = func(string, *lock.File) error {
		writeCalls++
		return errors.New("injected rollback write failure")
	}
	readCalls := 0
	adoptLockReads.unpx = func(string) (*lock.File, error) {
		readCalls++
		return nil, errors.New("injected verification read failure")
	}
	err := rollbackAdoptedUntracked(candidate, unpxPath, observed, nil, adoptResolution{Source: "owner/repo", Path: "skills/pdf"})
	if err == nil || err.Code != "lock-read-failed" || adoptRollbackOwnership(err) != "unknown" || writeCalls != 1 || readCalls != 1 {
		t.Fatalf("rollback verification error = %+v, ownership = %q, writes = %d, reads = %d", err, adoptRollbackOwnership(err), writeCalls, readCalls)
	}
	if _, remains := observed.Skills["pdf"]; remains {
		t.Fatal("rollback test did not use the delete-record write path")
	}
}

func TestAdoptRecoveryAppliedNpxRemovalErrorCompletes(t *testing.T) {
	local := "local"
	fixture := writeAdoptRecoveryFixture(t, "pdf", "remote", &local, true, true)
	original := adoptLockWrites
	t.Cleanup(func() { adoptLockWrites = original })
	adoptLockWrites.npx = func(path string, file *uplock.RawFile) error {
		if err := uplock.WriteRaw(path, file); err != nil {
			return err
		}
		return errors.New("applied npx removal then failed")
	}
	candidate := &adoptCandidate{Name: "pdf", Scope: "project", Origin: "untracked", CanonicalPath: fixture.canonical, RecoveryPath: fixture.metadataPath}
	outcome, recoverErr := recoverAdoptBackup(candidate)
	if recoverErr != nil {
		t.Fatalf("applied npx removal recovery error = %+v", recoverErr)
	}
	if outcome.state != "completed" || outcome.ownership != "recorded" {
		t.Fatalf("applied npx removal outcome = %+v", outcome)
	}
	if _, err := os.Stat(fixture.metadataPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("completed recovery metadata remains: %v", err)
	}
}

func TestAdoptFinalCleanupRechecksCanonicalAfterBackupHash(t *testing.T) {
	t.Run("normal success", func(t *testing.T) {
		project, canonical, _ := setupAdoptContentMismatchProject(t)
		chdir(t, project)
		original := adoptContentHash
		t.Cleanup(func() { adoptContentHash = original })
		adoptContentHash = func(path string) (string, error) {
			hash, err := computeHash(path)
			if err == nil && strings.Contains(filepath.Base(path), "-") && filepath.Base(filepath.Dir(path)) == adoptBackupDirName {
				if writeErr := os.WriteFile(filepath.Join(canonical, "SKILL.md"), []byte("edited during backup hash"), 0o644); writeErr != nil {
					t.Fatal(writeErr)
				}
			}
			return hash, err
		}
		var out, errOut bytes.Buffer
		args := []string{"adopt", "pdf", "-p", "-y", "--json", "--content", "pdf=replace"}
		if code := Main(args, &out, &errOut); code != ExitError {
			t.Fatalf("normal cleanup edit exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
		}
		matches, err := filepath.Glob(filepath.Join(project, ".agents", "skills", adoptBackupDirName, "*.json"))
		if err != nil || len(matches) != 1 {
			t.Fatalf("normal cleanup metadata = %v, err = %v", matches, err)
		}
	})
	t.Run("completed recovery", func(t *testing.T) {
		local := "local"
		fixture := writeAdoptRecoveryFixture(t, "pdf", "remote", &local, true, false)
		original := adoptContentHash
		t.Cleanup(func() { adoptContentHash = original })
		backupHashes := 0
		adoptContentHash = func(path string) (string, error) {
			hash, err := computeHash(path)
			if err == nil && path == fixture.backup {
				backupHashes++
				if backupHashes == 2 {
					if writeErr := os.WriteFile(filepath.Join(fixture.canonical, "SKILL.md"), []byte("edited during recovery backup hash"), 0o644); writeErr != nil {
						t.Fatal(writeErr)
					}
				}
			}
			return hash, err
		}
		candidate := &adoptCandidate{Name: "pdf", Scope: "project", Origin: "untracked", CanonicalPath: fixture.canonical, RecoveryPath: fixture.metadataPath}
		_, recoverErr := recoverAdoptBackup(candidate)
		if recoverErr == nil || recoverErr.Code != "ownership-verification-failed" {
			t.Fatalf("recovery cleanup edit error = %+v", recoverErr)
		}
		if _, err := os.Stat(fixture.backup); err != nil {
			t.Fatalf("backup removed after canonical edit: %v", err)
		}
		if _, err := os.Stat(fixture.metadataPath); err != nil {
			t.Fatalf("metadata removed after canonical edit: %v", err)
		}
	})
}

func TestAdoptRecoveryRealMutexContentionExactMessage(t *testing.T) {
	local := "local"
	fixture := writeAdoptRecoveryFixture(t, "pdf", "remote", &local, true, false)
	unpxPath := filepath.Join(fixture.project, "unpx-lock.json")
	release, err := lock.Acquire(unpxPath)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json"}, &out, &errOut); code != ExitError {
		t.Fatalf("real contention exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	want := fmt.Sprintf("failed to acquire ownership locks for %q: another unpx process is running", "project:untracked:pdf")
	var envelope adoptEnvelope
	if err := json.Unmarshal(out.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if len(envelope.Results) != 1 || envelope.Results[0].Error == nil || envelope.Results[0].Error.Message != want {
		t.Fatalf("real contention JSON = %+v, want %q", envelope.Results, want)
	}
	var textOut, textErr bytes.Buffer
	if code := Main([]string{"adopt", "pdf", "-p", "-y"}, &textOut, &textErr); code != ExitError {
		t.Fatalf("real contention text exit = %d, stdout = %s, stderr = %s", code, textOut.String(), textErr.String())
	}
	if !strings.Contains(textOut.String(), want+"\n") {
		t.Fatalf("real contention stdout = %q, stderr = %q", textOut.String(), textErr.String())
	}
}

func TestAdoptRestoredRecoveryFinalReadFailureOwnershipUnknown(t *testing.T) {
	for _, lockName := range []string{"unpx", "npx"} {
		t.Run(lockName, func(t *testing.T) {
			local := "local"
			fixture := writeAdoptRecoveryFixture(t, "pdf", "local", &local, false, false)
			original := adoptLockReads
			t.Cleanup(func() { adoptLockReads = original })
			if lockName == "unpx" {
				calls := 0
				adoptLockReads.unpx = func(path string) (*lock.File, error) {
					calls++
					if calls == 2 {
						return nil, errors.New("final unpx read failure")
					}
					return lock.Read(path)
				}
			} else {
				calls := 0
				adoptLockReads.npx = func(path string, global bool) (*uplock.RawFile, error) {
					calls++
					if calls == 2 {
						return nil, errors.New("final npx read failure")
					}
					return uplock.ReadRaw(path, global)
				}
			}
			var out, errOut bytes.Buffer
			if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json"}, &out, &errOut); code != ExitError {
				t.Fatalf("final %s read exit = %d, stdout = %s, stderr = %s", lockName, code, out.String(), errOut.String())
			}
			var envelope adoptEnvelope
			if err := json.Unmarshal(out.Bytes(), &envelope); err != nil {
				t.Fatal(err)
			}
			if len(envelope.Results) != 1 || envelope.Results[0].OwnershipResult == nil || *envelope.Results[0].OwnershipResult != "unknown" {
				t.Fatalf("final %s read result = %+v", lockName, envelope.Results)
			}
			if envelope.Results[0].Error == nil || envelope.Results[0].Error.Code != "lock-read-failed" {
				t.Fatalf("final %s read error = %+v", lockName, envelope.Results[0].Error)
			}
			if _, err := os.Stat(fixture.backup); err != nil {
				t.Fatalf("final %s read failure removed backup: %v", lockName, err)
			}
		})
	}
}

func TestAdoptRecoveryRejectsInapplicableAssignmentsExactly(t *testing.T) {
	for _, assignment := range []string{"--content", "--source", "--path"} {
		for _, jsonOutput := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/json=%t", assignment, jsonOutput), func(t *testing.T) {
				local := "local"
				fixture := writeAdoptRecoveryFixture(t, "pdf", "remote", &local, true, false)
				value := "pdf=owner/repo"
				switch assignment {
				case "--path":
					value = "pdf=skills/pdf"
				case "--content":
					value = "pdf=preserve"
				}
				before := readAdoptSecondFile(t, fixture.metadataPath)
				var out, errOut bytes.Buffer
				args := []string{"adopt", "pdf", "-p", "-y", assignment, value}
				if jsonOutput {
					args = append(args, "--json")
				}
				if code := Main(args, &out, &errOut); code != ExitUsage {
					t.Fatalf("recovery %s exit = %d, stdout = %s, stderr = %s", assignment, code, out.String(), errOut.String())
				}
				want := fmt.Sprintf("%s is not applicable to %q", assignment, "pdf")
				if jsonOutput {
					var envelope adoptEnvelope
					if err := json.Unmarshal(out.Bytes(), &envelope); err != nil {
						t.Fatal(err)
					}
					if len(envelope.Errors) != 1 || envelope.Errors[0].Code != "inapplicable-input-key" || envelope.Errors[0].Message != want {
						t.Fatalf("recovery %s errors = %+v, want %q", assignment, envelope.Errors, want)
					}
				} else if !strings.Contains(errOut.String(), want+"\n") || strings.Contains(errOut.String(), "interrupted replacement") {
					t.Fatalf("recovery %s text = %q, want exact template", assignment, errOut.String())
				}
				if got := readAdoptSecondFile(t, fixture.metadataPath); got != before {
					t.Fatal("recovery assignment changed metadata")
				}
				if _, err := os.Stat(fixture.backup); err != nil {
					t.Fatalf("recovery assignment changed backup: %v", err)
				}
			})
		}
	}
}

func TestAdoptRestoredRecoveryFinalRecordOwnershipOutputs(t *testing.T) {
	for _, test := range []struct {
		name       string
		mutateUnpx func(*lock.File)
		keepNpx    bool
		ownership  string
	}{
		{name: "inconsistent unpx record", mutateUnpx: func(file *lock.File) {
			entry := file.Skills["pdf"]
			entry.Source = "wrong/source"
			file.Skills["pdf"] = entry
		}, ownership: "recorded"},
		{name: "remaining npx record", mutateUnpx: func(*lock.File) {}, keepNpx: true, ownership: "dual-tracked"},
	} {
		for _, jsonOutput := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/json=%t", test.name, jsonOutput), func(t *testing.T) {
				local := "local"
				fixture := writeAdoptRecoveryFixture(t, "pdf", "remote", &local, true, true)
				originalReads := adoptLockReads
				t.Cleanup(func() { adoptLockReads = originalReads })
				adoptLockReads.unpx = func(path string) (*lock.File, error) {
					file, err := lock.Read(path)
					if err == nil {
						test.mutateUnpx(file)
					}
					return file, err
				}
				if test.keepNpx {
					adoptLockReads.npx = func(path string, global bool) (*uplock.RawFile, error) {
						file, err := uplock.ReadRaw(path, global)
						if err == nil {
							file.Skills["pdf"] = json.RawMessage(`{"source":"owner/repo"}`)
						}
						return file, err
					}
				}
				var metadata adoptBackupMetadata
				metadataBytes, err := os.ReadFile(fixture.metadataPath)
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(metadataBytes, &metadata); err != nil {
					t.Fatal(err)
				}
				candidate := &adoptCandidate{Name: "pdf", CanonicalPath: metadata.CanonicalPath, Scope: "project", Origin: "untracked"}
				replacement := adoptReplacement{metadata: metadata, backupPath: fixture.backup}
				unpxLock, err := lock.Read(fixture.project + "/unpx-lock.json")
				if err != nil {
					t.Fatal(err)
				}
				npxLock, err := uplock.ReadRaw(fixture.project+"/skills-lock.json", false)
				if err != nil {
					t.Fatal(err)
				}
				outcome, recoveryErr := recoverAdoptReplacementLocked(candidate, replacement, fixture.project+"/unpx-lock.json", fixture.project+"/skills-lock.json", unpxLock, npxLock)
				if recoveryErr == nil || recoveryErr.Code != "ownership-verification-failed" || outcome.ownership != test.ownership {
					t.Fatalf("final record outcome = %+v, error = %+v, want %s", outcome, recoveryErr, test.ownership)
				}
				var out bytes.Buffer
				result := &adoptResult{adoptPlanEntry: adoptPlanEntry{Selector: candidate.Selector(), Name: "pdf", Scope: "project", Origin: "untracked"}, Status: "failed", OwnershipResult: new(outcome.ownership), Error: recoveryErr}
				envelope := adoptEnvelope{Version: 1, Command: "adopt", Results: []adoptResult{*result}, Summary: adoptSummary{Failed: 1}}
				if jsonOutput {
					if err := json.NewEncoder(&out).Encode(envelope); err != nil {
						t.Fatal(err)
					}
					var decoded adoptEnvelope
					if err := json.Unmarshal(out.Bytes(), &decoded); err != nil {
						t.Fatal(err)
					}
					if len(decoded.Results) != 1 || decoded.Results[0].OwnershipResult == nil || *decoded.Results[0].OwnershipResult != test.ownership {
						t.Fatalf("final record result = %+v, want %s", decoded.Results, test.ownership)
					}
				} else {
					printAdoptResults(&out, []adoptResult{*result})
					if !strings.Contains(out.String(), "ownership: "+adoptFailedOwnershipPhrase(new(test.ownership))) {
						t.Fatalf("final record text = %q, want ownership %s", out.String(), test.ownership)
					}
				}
				if _, err := os.Stat(fixture.backup); err != nil {
					t.Fatalf("inconsistent final records removed backup: %v", err)
				}
			})
		}
	}
}
